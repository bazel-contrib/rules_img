package registryopts

import (
	"net/http"
	"net/url"
	"time"

	"github.com/google/go-containerregistry/pkg/logs"
)

// redirectRefreshAttempts bounds how many fresh redirects are requested for one
// rejected redirect hop.
const redirectRefreshAttempts = 3

// WrapRedirectRefresh wraps base so that a redirect target which rejects us with
// 403 Forbidden is retried with a fresh redirect from the registry.
//
// A registry backed by object storage (Harbor or distribution on S3, for example)
// answers a blob HEAD or GET with a redirect to a pre-signed URL that carries its
// own short-lived credentials. When the storage rejects that URL -- it expired,
// or the registry signed it with storage credentials that were rotated out --
// retrying the hop cannot help: it resends the same URL. Asking the registry
// again can, because the registry signs a new one (bazel-contrib/rules_img#901).
//
// net/http follows redirects in the client, above every transport, so this
// wrapper works from both ends of a redirect. On the way out of a GET or HEAD
// that comes back as a redirect, it records its own request as the response's
// Request; the client then hands that response to the hop as req.Response. When
// such a hop answers 403, the wrapper re-sends the recorded registry request
// (with the credentials go-cr attached to it), follows the fresh redirect itself,
// and returns whatever the new URL answers. It gives up after
// redirectRefreshAttempts and returns the original 403.
//
// Following a redirect inside a transport bypasses the client's CheckRedirect,
// so a fresh redirect is followed only to the same scheme and host as the hop
// that failed, which the client already allowed. A redirect anywhere else, or a
// registry that answers the re-sent request with anything but a redirect (an
// expired token, a missing blob), ends the refresh with the original 403.
//
// It must sit below go-cr's auth wrapping, which [Options.WithTransport]
// guarantees, so the recorded registry request already carries its credentials
// and the hops (which go-cr does not authenticate for a foreign host) carry none.
func WrapRedirectRefresh(base http.RoundTripper) http.RoundTripper {
	return wrapRedirectRefresh(base, retryBaseDelay())
}

func wrapRedirectRefresh(base http.RoundTripper, baseDelay time.Duration) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &redirectRefreshTransport{inner: base, baseDelay: baseDelay}
}

type redirectRefreshTransport struct {
	inner http.RoundTripper
	// baseDelay is the pause before the second refresh; it doubles after that.
	// The first refresh goes out at once.
	baseDelay time.Duration
}

func (t *redirectRefreshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	if isRefreshableRead(req) && redirectLocation(resp) != "" {
		// Remember the request at this level -- authenticated, and not yet
		// re-addressed by a gateway below -- so a rejected hop can re-send it.
		resp.Request = req
		return resp, nil
	}
	if resp.StatusCode != http.StatusForbidden || !isRefreshableRead(req) || req.Response == nil {
		return resp, nil
	}
	origin := req.Response.Request
	if origin == nil || !isRefreshableRead(origin) {
		return resp, nil
	}
	return t.refresh(req, origin, resp)
}

// refresh asks the registry for a fresh redirect up to redirectRefreshAttempts
// times and returns the first answer from a fresh URL that is not 403. When no
// fresh URL can be had, it returns rejected, the 403 the original hop got.
func (t *redirectRefreshTransport) refresh(hop, origin *http.Request, rejected *http.Response) (*http.Response, error) {
	ctx := hop.Context()
	// Keep the 403 readable while we try again: it is the answer if we give up.
	rejected.Body = drainAndReplace(rejected.Body)
	delay := t.baseDelay
	for attempt := range redirectRefreshAttempts {
		if attempt > 0 && delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
			delay *= 2
		}
		logs.Warn.Printf("redirect target %s answered 403 Forbidden; asking %s for a fresh redirect (attempt %d/%d)",
			requestTarget(hop.URL), requestTarget(origin.URL), attempt+1, redirectRefreshAttempts)

		redirect, err := t.inner.RoundTrip(origin.Clone(ctx))
		if err != nil {
			return nil, err
		}
		target, ok := sameOriginRedirect(redirect, origin.URL, hop.URL)
		redirect.Body.Close()
		if !ok {
			return rejected, nil
		}

		next := hop.Clone(ctx)
		next.URL = target
		redirect.Request = origin
		next.Response = redirect
		resp, err := t.inner.RoundTrip(next)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusForbidden {
			return resp, nil
		}
		resp.Body.Close()
	}
	return rejected, nil
}

// isRefreshableRead reports whether req can be re-sent as is: a GET or HEAD
// without a body.
func isRefreshableRead(req *http.Request) bool {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return false
	}
	return req.Body == nil || req.Body == http.NoBody
}

// redirectLocation returns the Location of a redirect response net/http follows,
// or "" for any other response.
func redirectLocation(resp *http.Response) string {
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return resp.Header.Get("Location")
	}
	return ""
}

// sameOriginRedirect resolves the Location of redirect, a response to a request
// for from, and reports whether it points at the same scheme and host as
// previous, the redirect target that was already allowed.
func sameOriginRedirect(redirect *http.Response, from, previous *url.URL) (*url.URL, bool) {
	location := redirectLocation(redirect)
	if location == "" {
		return nil, false
	}
	target, err := from.Parse(location)
	if err != nil {
		return nil, false
	}
	if target.Scheme != previous.Scheme || target.Host != previous.Host {
		return nil, false
	}
	return target, true
}
