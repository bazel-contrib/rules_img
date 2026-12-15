// Package registryopts centralizes the go-containerregistry remote.Options that
// the img tool enforces for every registry operation: multi-keychain
// authentication, a patient retry backoff and predicate (extended to also
// retry HTTP/2 stream resets, which go-cr's own default predicate misses), a
// transport routed through the oci-distribution-gateway (when one is
// configured) that honors a registry's Retry-After header, accounts for how
// many requests are in flight, sends a blob mount without go-cr's origin
// parameter and asks the registry for a fresh redirect when a pre-signed redirect
// target rejects us, and a default concurrency.
//
// Callers assemble options through a small builder so the enforced defaults live
// in one place while still allowing per-call additions and overrides:
//
//	pushOpts, err := registryopts.Push()          // auth + retry + gateway/Retry-After transport + jobs
//	if err != nil { ... }
//	pusher, err := remote.NewPusher(pushOpts.WithJobs(n).Remote()...)
//
// Because go-cr applies options in order (last wins), any option added via
// With/WithJobs/WithTransport overrides the corresponding default.
//
// It also holds the process-wide insecure-registry switch (the global --insecure
// flag / IMG_INSECURE). Insecure mode has two halves, both of which a caller
// must honor: the transport built here skips TLS verification, and references
// must be parsed with [NameOptions] so the registry resolves to http:// instead
// of https://.
package registryopts

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/auth/registry"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/gateway"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/referrers"
)

// Environment variables that tune how registry pushes and pulls retry on
// transient failures (rate limits, 5xx, network flakes). They apply to every
// go-cr registry operation the img tool performs.
const (
	// EnvRetryMaxAttempts caps the number of attempts (initial try + retries)
	// for a single registry request. Must be >= 1; values below 1 are clamped
	// to 1 (which disables retrying).
	EnvRetryMaxAttempts = "IMG_REGISTRY_RETRY_MAX_ATTEMPTS"
	// EnvRetryBaseDelay is the initial backoff delay (a Go duration string like
	// "1s" or "500ms"). Subsequent delays grow exponentially.
	EnvRetryBaseDelay = "IMG_REGISTRY_RETRY_BASE_DELAY"
	// EnvRetryMaxDelay caps a single backoff/Retry-After wait (a Go duration
	// string). It bounds both the exponential backoff and how long we honor a
	// server's Retry-After header.
	EnvRetryMaxDelay = "IMG_REGISTRY_RETRY_MAX_DELAY"
)

// EnvInsecure enables insecure registry access for every registry operation,
// exactly like the global --insecure flag: references address their registry over
// plain HTTP and TLS certificates are not verified. Any non-empty value other
// than "0"/"false" enables it, so both IMG_INSECURE=1 and IMG_INSECURE=true work
// and an empty value (as set by a Bazel RunEnvironmentInfo default) leaves it
// disabled.
const EnvInsecure = "IMG_INSECURE"

// insecure is the process-wide insecure-registry switch. It is initialized from
// EnvInsecure and can be overridden by [SetInsecure] (the global --insecure
// flag). It is read from every goroutine that builds a reference or a transport,
// hence the atomic.
var insecure atomic.Bool

// insecureExplicit records that EnvInsecure or [SetInsecure] decided the value,
// so that a build-time default from a deploy manifest ([SetInsecureDefault])
// knows to keep its hands off.
var insecureExplicit atomic.Bool

func init() {
	value, explicit := insecureFromEnv()
	insecure.Store(value)
	insecureExplicit.Store(explicit)
}

// SetInsecure enables or disables insecure registry access for the rest of the
// process. It is called by the global --insecure flag before any subcommand runs
// and overrides EnvInsecure.
func SetInsecure(enabled bool) {
	insecure.Store(enabled)
	insecureExplicit.Store(true)
}

// SetInsecureDefault applies a build-time default -- the insecure setting
// recorded in a deploy manifest -- for the rest of the process. Unlike
// [SetInsecure] it is only a default: an explicit IMG_INSECURE (including
// IMG_INSECURE=0) or --insecure keeps whatever it decided, so the precedence
// stays manifest < environment < flag.
func SetInsecureDefault(enabled bool) {
	if insecureExplicit.Load() {
		return
	}
	insecure.Store(enabled)
}

// Insecure reports whether registries are addressed insecurely: over plain HTTP
// and without verifying TLS certificates.
func Insecure() bool {
	return insecure.Load()
}

// insecureFromEnv reports whether EnvInsecure asks for insecure registry access,
// and whether it said anything at all. An unset or empty value (as set by a
// Bazel RunEnvironmentInfo default) says nothing.
func insecureFromEnv() (value bool, explicit bool) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvInsecure))) {
	case "":
		return false, false
	case "0", "false":
		return false, true
	default:
		return true, true
	}
}

// NameOptions returns the go-cr name-parsing options that every registry
// reference must be parsed with, appended to the given ones: in insecure mode
// name.Insecure, which makes the reference's registry resolve to http:// instead
// of https://. Without it, go-cr would still speak HTTPS to a plain-HTTP
// registry (unless the host happens to look local to go-cr, e.g. "localhost:5000"),
// which fails with "server gave HTTP response to HTTPS client".
//
// Pass it at every site that turns a registry/repository string into a
// name.Reference:
//
//	ref, err := name.NewTag(reg+"/"+repo+":"+tag, registryopts.NameOptions()...)
func NameOptions(opts ...name.Option) []name.Option {
	if !Insecure() {
		return opts
	}
	all := make([]name.Option, 0, len(opts)+1)
	all = append(all, opts...)
	return append(all, name.Insecure)
}

// DefaultJobs is the default registry concurrency (concurrent manifest pushes,
// and the per-pusher concurrent blob transfers via remote.WithJobs). It matches
// go-containerregistry's remote/crane library default of 4, keeping the number
// of concurrent registry requests modest so operations are less likely to trip
// server-side rate limits (HTTP 429). Commands may override it (for example
// `img deploy` defaults to GOMAXPROCS); users override it with --jobs.
//
// On its own, jobs is a per-fan-out limit rather than a total: go-cr applies it
// again inside every push (once for a manifest's children, once more for an
// image's layers), so the requests actually in flight are the product of the
// nested limits. Commands pass their jobs value to [LimitConcurrencyToJobs] to
// make it the total for the destination registry.
const DefaultJobs = 4

const (
	defaultRetryMaxAttempts = 6
	defaultRetryBaseDelay   = 1 * time.Second
	defaultRetryMaxDelay    = 60 * time.Second
	retryBackoffFactor      = 2.0
	retryBackoffJitter      = 0.2
	// retryAfterMaxBodyDrain bounds how much of a rate-limit response body we
	// buffer before sleeping, matching go-cr's own 64 KiB error-body limit.
	retryAfterMaxBodyDrain = 64 * 1024
)

// Options is a builder over the go-cr remote.Options that the img tool enforces
// for registry operations. It is immutable: With/WithJobs/WithTransport return a
// new Options, so a value returned by Default/Push/Pull can be safely branched.
type Options struct {
	opts []remote.Option
}

// Default returns the transport-independent enforced defaults: multi-keychain
// auth, retry backoff, and default concurrency. In insecure mode it also installs
// [BaseTransport] so that untrusted TLS certificates are accepted; callers that
// override the transport must build theirs on top of [BaseTransport] to keep that
// property. Callers routing through the gateway should use [Push]/[Pull]; callers
// with a bespoke transport (caching, redirect, ...) start here and add
// [Options.WithTransport].
func Default() *Options {
	opts := []remote.Option{
		registry.WithAuthFromMultiKeychain(),
		RetryBackoffOption(),
		RetryPredicateOption(),
		remote.WithJobs(DefaultJobs),
	}
	if Insecure() {
		opts = append(opts, remote.WithTransport(wrapEntry(BaseTransport())))
	}
	return &Options{opts: opts}
}

// Push returns the enforced defaults for push (write) operations, including a
// transport routed through the push gateway (when configured) that honors
// Retry-After.
func Push() (*Options, error) {
	return withGatewayTransport(gateway.ModePush)
}

// Pull returns the enforced defaults for pull (read) operations, including a
// transport routed through the pull gateway (when configured) that honors
// Retry-After.
func Pull() (*Options, error) {
	return withGatewayTransport(gateway.ModePull)
}

func withGatewayTransport(mode gateway.Mode) (*Options, error) {
	t, err := Transport(mode)
	if err != nil {
		return nil, err
	}
	return Default().WithTransport(t), nil
}

// With returns a copy of o with the given options appended. Because go-cr
// applies options in order, later options override earlier defaults of the same
// kind.
func (o *Options) With(opts ...remote.Option) *Options {
	if len(opts) == 0 {
		return o
	}
	merged := make([]remote.Option, 0, len(o.opts)+len(opts))
	merged = append(merged, o.opts...)
	merged = append(merged, opts...)
	return &Options{opts: merged}
}

// WithJobs overrides the default concurrency. Non-positive values are ignored
// (go-cr rejects WithJobs(<=0)), leaving the existing value in place.
func (o *Options) WithJobs(jobs int) *Options {
	if jobs <= 0 {
		return o
	}
	return o.With(remote.WithJobs(jobs))
}

// WithTransport overrides the default transport, e.g. for a caller that wraps
// its own caching or redirect transport. Wrap the replacement with
// [WrapRetryAfter] if it should also honor Retry-After.
//
// Whatever transport a caller brings is wrapped with [WrapMountOrigin], so a blob
// mount never carries go-cr's origin parameter, and with [WrapRedirectRefresh],
// so a redirect target that rejects us asks the registry for a fresh redirect;
// and the blobs a registry has are reported to the observer of the request's
// context (see [WithBlobObserver]). This is the one place every registry transport of the img tool enters go-cr,
// and it is above any gateway routing the caller's transport does -- which is
// where both wrappers belong: the mount-origin workaround for as long as it has
// to exist at all (it works around a go-cr bug; see [WrapMountOrigin]), the
// redirect refresh because it must see requests as go-cr addressed and
// authenticated them.
func (o *Options) WithTransport(rt http.RoundTripper) *Options {
	return o.With(remote.WithTransport(wrapEntry(rt)))
}

// wrapEntry wraps a transport the way it has to be wrapped where it enters
// go-cr: see [Options.WithTransport]. Outermost, the blobs a registry has are
// reported to the BlobObserver of the request's context, if any (see
// [WithBlobObserver]), as go-cr addressed them.
func wrapEntry(rt http.RoundTripper) http.RoundTripper {
	return wrapBlobObserver(WrapMountOrigin(WrapRedirectRefresh(rt)))
}

// Remote returns the assembled options to pass to go-cr (remote.Get, NewPusher,
// Write, Layer, ...).
func (o *Options) Remote() []remote.Option {
	return o.opts
}

// Referrers returns the options for listing and pushing referrers over
// transport (see package referrers), with the credentials and retry backoff
// that [Default] enforces. A nil transport is [BaseTransport].
func Referrers(transport http.RoundTripper) referrers.Options {
	if transport == nil {
		transport = BaseTransport()
	}
	return referrers.Options{
		Transport: transport,
		Keychain:  registry.Keychain(),
		Remote:    Default().WithTransport(transport).Remote(),
		Backoff:   RetryBackoff(),
	}
}

// Transport builds the base transport for the given gateway mode: gateway
// routing (when configured), instrumented for concurrency and wrapped to honor
// Retry-After. Commands that share one transport across several pushers (e.g.
// `img deploy`) can build it once here and pass it to [Options.WithTransport].
func Transport(mode gateway.Mode) (http.RoundTripper, error) {
	base, err := gateway.WrapTransport(BaseTransport(), mode)
	if err != nil {
		return nil, err
	}
	role := RoleSource
	if mode == gateway.ModePush {
		role = RoleDestination
	}
	// Concurrency accounting sits below Retry-After pacing (so a rate-limit wait
	// does not occupy a slot) and above the gateway (so requests are logged
	// against the registry they address, not the gateway).
	return WrapRetryAfter(WrapConcurrency(base, role)), nil
}

// DirectTransport builds a transport that talks to registries without gateway
// routing: concurrency accounting plus Retry-After pacing over [BaseTransport].
// Server-side components that must reach the registry themselves (the BES syncer,
// the OCI ref-graph sync) use it instead of [Transport]. It carries both
// directions, so its requests are attributed by method ([RoleAuto]).
func DirectTransport() http.RoundTripper {
	return WrapRetryAfter(WrapConcurrency(BaseTransport(), RoleAuto))
}

// BaseTransport returns the transport every registry request starts from:
// go-cr's remote.DefaultTransport, or -- in insecure mode -- a clone of it that
// accepts untrusted (e.g. self-signed or expired) TLS certificates. This mirrors
// what crane's --insecure does to its default transport. Callers that build a
// bespoke transport (caching, gateway routing, ...) should wrap this rather than
// remote.DefaultTransport so insecure mode keeps working.
//
// Like remote.DefaultTransport, the returned transport is shared, so all callers
// keep using one connection pool.
func BaseTransport() http.RoundTripper {
	if !Insecure() {
		return remote.DefaultTransport
	}
	return insecureTransport()
}

// insecureTransport is the shared TLS-verification-skipping clone of
// remote.DefaultTransport, built at most once. remote.DefaultTransport itself is
// never mutated: it is shared with every other go-cr user in the process.
var insecureTransport = sync.OnceValue(func() http.RoundTripper {
	base, ok := remote.DefaultTransport.(*http.Transport)
	if !ok {
		return remote.DefaultTransport
	}
	clone := base.Clone()
	clone.TLSClientConfig = &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // requested via --insecure / IMG_INSECURE
	}
	return clone
})

// RetryBackoff returns the exponential backoff policy used for registry
// operations. It deliberately replaces go-cr's short default (3 attempts over
// ~4 seconds) with a more patient policy so that transient rate limits
// (HTTP 429 TOOMANYREQUESTS) and 5xx/network blips are ridden out instead of
// failing the build. The policy is configurable via the IMG_REGISTRY_RETRY_*
// environment variables.
//
// go-cr applies this to BOTH the writer-level retry it uses for manifest/blob
// uploads (remote.Write*/Pusher) AND the transport-level retry it uses for
// reads (remote.Get/Layer/...), so a single option covers pushes and pulls.
//
// Note: Cap (from EnvRetryMaxDelay) clamps each individual wait; if Cap is set
// smaller than base*factor^(attempts-1) the effective number of attempts is
// reduced, because go-cr's backoff ends the loop once a wait would exceed Cap.
func RetryBackoff() remote.Backoff {
	return remote.Backoff{
		Duration: retryBaseDelay(),
		Factor:   retryBackoffFactor,
		Jitter:   retryBackoffJitter,
		Steps:    retryMaxAttempts(),
		Cap:      retryMaxDelay(),
	}
}

// RetryBackoffOption returns the go-cr remote.Option that installs
// [RetryBackoff]. It is part of the [Default] option set; it must be supplied
// when a Pusher/Puller is first constructed, since options attached to a reused
// Pusher/Puller (remote.Reuse) are ignored.
func RetryBackoffOption() remote.Option {
	return remote.WithRetryBackoff(RetryBackoff())
}

// RetryPredicateOption returns the go-cr remote.Option that installs
// [retryPredicate] in place of go-cr's own default. Like [RetryBackoffOption],
// it must be supplied when a Pusher/Puller is first constructed, since options
// attached to a reused Pusher/Puller (remote.Reuse) are ignored.
func RetryPredicateOption() remote.Option {
	return remote.WithRetryPredicate(retryPredicate)
}

// retryPredicate decides whether go-cr should retry a registry request. It
// reimplements go-cr's own default predicate (network errors that either
// implement Temporary() or are one of a handful of sentinel errors) and adds
// one more case go-cr misses entirely: an HTTP/2 stream reset such as
// "stream error: stream ID N; INTERNAL_ERROR; received from peer", which we
// have seen a registry send back on a blob-upload PATCH.
//
// That error is per-stream, not per-connection: the server tore down this one
// request without closing the underlying connection, typically because a
// pooled HTTP/2 stream raced the server reclaiming it. Go's http2.StreamError
// implements neither Temporary() nor any of go-cr's sentinel errors, so
// without this it is never retried. It is safe to retry here for the same
// reason a plain TCP reset already is: the resumable upload protocol behind
// our PATCH chunk requests tracks progress server-side by offset, so
// re-issuing the request (which go-cr does, rebuilding the body from
// GetBody) resumes cleanly.
//
// We deliberately re-run go-cr's own checks (rather than only adding the
// http2 case) because remote.WithRetryPredicate replaces go-cr's default
// outright instead of extending it.
func retryPredicate(err error) bool {
	if isTemporary(err) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, net.ErrClosed) ||
		isHTTP2StreamError(err) {
		return true
	}
	return false
}

// isTemporary mirrors go-cr's internal retry.IsTemporary: true if err
// implements Temporary() and it returns true, ignoring a context deadline
// (which retrying cannot fix).
func isTemporary(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	type temporary interface{ Temporary() bool }
	te, ok := err.(temporary)
	return ok && te.Temporary()
}

// http2StreamError structurally mirrors the unexported
// net/http/internal/http2.StreamError so [isHTTP2StreamError] can recognize
// one via errors.As without importing an internal package (which Go's module
// boundary forbids from outside net/http). That type implements a custom As
// method specifically to support this: its doc comment says it "permits
// converting a StreamError into a x/net/http2.StreamError", matching purely
// by field name/order and convertibility, which our identically-shaped struct
// satisfies too. If the standard library ever changes StreamError's fields,
// this simply stops matching (isHTTP2StreamError returns false) rather than
// failing to compile.
type http2StreamError struct {
	StreamID uint32
	Code     uint32
	Cause    error
}

func (http2StreamError) Error() string { return "http2 stream error" }

// isHTTP2StreamError reports whether err is (or wraps) an HTTP/2 stream-level
// reset, as opposed to a connection-level failure.
func isHTTP2StreamError(err error) bool {
	var se http2StreamError
	return errors.As(err, &se)
}

// WrapRetryAfter wraps base so that a rate-limit response carrying a
// Retry-After header pauses for the server-directed duration before the
// response is returned. go-cr retries 429/503 responses but ignores
// Retry-After and uses a fixed exponential backoff; without this wrapper a
// registry that asks us to "try again in 10 seconds" is retried too early and
// the request fails. This wrapper only paces — it never retries on its own;
// go-cr's retry loop re-issues the request (rebuilding its body) after we
// return. It is meant to sit below go-cr's auth/retry wrapping (i.e. passed via
// remote.WithTransport), so it never interferes with the 401 token refresh.
//
// Because it cannot observe go-cr's remaining retry budget, it also paces before
// the final (already-exhausted) attempt's response is returned. That is a
// bounded extra wait (at most EnvRetryMaxDelay) on an operation that is about to
// fail anyway, which we accept in exchange for honoring Retry-After on every
// non-terminal attempt.
func WrapRetryAfter(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &retryAfterTransport{inner: base, maxDelay: retryMaxDelay()}
}

type retryAfterTransport struct {
	inner    http.RoundTripper
	maxDelay time.Duration
}

func (t *retryAfterTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	// Only 429 and 503 carry a meaningful Retry-After for our purposes.
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable {
		return resp, nil
	}
	delay, ok := parseRetryAfter(resp.Header.Get("Retry-After"))
	if !ok || delay <= 0 {
		return resp, nil
	}
	if t.maxDelay > 0 && delay > t.maxDelay {
		delay = t.maxDelay
	}
	// Buffer and restore the (small) error body so the connection returns to the
	// pool while we sleep and go-cr can still parse the structured error after
	// its retries are exhausted.
	resp.Body = drainAndReplace(resp.Body)

	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return resp, nil
	case <-req.Context().Done():
		resp.Body.Close()
		return nil, req.Context().Err()
	}
}

// drainAndReplace reads up to retryAfterMaxBodyDrain of body, closes it, and
// returns a fresh reader over the buffered bytes so the response stays
// re-readable after the underlying connection is released.
func drainAndReplace(body io.ReadCloser) io.ReadCloser {
	if body == nil {
		return http.NoBody
	}
	buf, _ := io.ReadAll(io.LimitReader(body, retryAfterMaxBodyDrain))
	body.Close()
	return io.NopCloser(bytes.NewReader(buf))
}

// parseRetryAfter parses an HTTP Retry-After header value, which may be either
// a non-negative number of seconds or an HTTP-date. It returns ok=false when
// the value is absent or unparseable.
func parseRetryAfter(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if when, err := http.ParseTime(v); err == nil {
		d := time.Until(when)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

func retryMaxAttempts() int {
	if v := os.Getenv(EnvRetryMaxAttempts); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			if n < 1 {
				return 1
			}
			return n
		}
	}
	return defaultRetryMaxAttempts
}

func retryBaseDelay() time.Duration {
	if v := os.Getenv(EnvRetryBaseDelay); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return defaultRetryBaseDelay
}

func retryMaxDelay() time.Duration {
	if v := os.Getenv(EnvRetryMaxDelay); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return defaultRetryMaxDelay
}
