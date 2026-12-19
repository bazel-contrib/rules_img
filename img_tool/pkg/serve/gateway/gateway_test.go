package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"

	clientgateway "github.com/bazel-contrib/rules_img/img_tool/pkg/gateway"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

const testUpstreamHost = "registry.test"

// fakeUpstreamRT is an in-memory registry used as the gateway's base transport.
// Using a RoundTripper (rather than httptest.NewServer) keeps the tests
// hermetic and avoids binding a network port.
type fakeUpstreamRT struct {
	// requests records the upstream requests observed, for assertions.
	requests []*http.Request
}

func (f *fakeUpstreamRT) RoundTrip(req *http.Request) (*http.Response, error) {
	f.requests = append(f.requests, req)
	resp := func(status int, hdr http.Header, body string) *http.Response {
		if hdr == nil {
			hdr = http.Header{}
		}
		return &http.Response{
			StatusCode:    status,
			Status:        http.StatusText(status),
			Header:        hdr,
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
			Request:       req,
		}
	}
	switch {
	case req.URL.Path == "/v2/":
		return resp(http.StatusOK, nil, ""), nil
	case strings.Contains(req.URL.Path, "/manifests/"):
		h := http.Header{}
		h.Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		h.Set("Docker-Content-Digest", "sha256:deadbeef")
		return resp(http.StatusOK, h, `{"schemaVersion":2}`), nil
	case strings.HasSuffix(req.URL.Path, "/blobs/uploads/"):
		h := http.Header{}
		// Relative Location the gateway must rewrite to an absolute upstream URL.
		h.Set("Location", "/v2/app/blobs/uploads/upload-id?_state=xyz")
		return resp(http.StatusAccepted, h, ""), nil
	default:
		return resp(http.StatusNotFound, nil, ""), nil
	}
}

// newTestHandler wires a gateway Handler driven by a compiled policy, for
// hermetic tests (anonymous keychain, discarded logs, fake upstream).
func newTestHandler(cp *CompiledPolicy, base http.RoundTripper) *Handler {
	return New(
		WithAuthorizer(cp),
		WithKeychain(authn.NewMultiKeychain()), // always anonymous, hermetic
		WithLogger(log.New(io.Discard, "", 0)),
		WithBaseTransport(base),
	)
}

// allowHostPolicy builds a policy allowing the given operations on any
// repository of host (a stand-in for the old global read/write toggles).
func allowHostPolicy(t *testing.T, host string, ops ...string) *CompiledPolicy {
	t.Helper()
	cp, err := compilePolicy(policyConfig{Version: 1, Rules: []ruleConfig{
		{Action: "allow", Registry: host, Repository: "**", Operations: ops},
	}})
	if err != nil {
		t.Fatalf("compilePolicy: %v", err)
	}
	return cp
}

func do(h *Handler, method, host, path string) *http.Response {
	return doBody(h, method, host, path, "")
}

func doBody(h *Handler, method, host, path, body string) *http.Response {
	r, _ := http.NewRequest(method, "http://gateway"+path, strings.NewReader(body))
	if host != "" {
		r.Header.Set(clientgateway.OriginalHostHeader, host)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Result()
}

type rotatingKeychain struct {
	resolutions int
}

func (k *rotatingKeychain) Resolve(target authn.Resource) (authn.Authenticator, error) {
	return k.ResolveContext(context.Background(), target)
}

func (k *rotatingKeychain) ResolveContext(context.Context, authn.Resource) (authn.Authenticator, error) {
	k.resolutions++
	return &authn.Basic{Username: "AWS", Password: fmt.Sprintf("token-%d", k.resolutions)}, nil
}

type expiringAuthUpstream struct {
	rejectedStatus   int
	acceptedPassword string
	attempts         int
}

func (u *expiringAuthUpstream) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/v2/" {
		return upstreamResponse(http.StatusUnauthorized, http.Header{
			"WWW-Authenticate": {`Basic realm="registry.test"`},
		}, ""), nil
	}
	u.attempts++
	_, password, ok := req.BasicAuth()
	if !ok || password != u.acceptedPassword {
		return upstreamResponse(u.rejectedStatus, nil, "rejected"), nil
	}
	return upstreamResponse(http.StatusOK, http.Header{
		"Content-Type": {"application/vnd.oci.image.manifest.v1+json"},
	}, `{"schemaVersion":2}`), nil
}

func newAuthRefreshHandler(t *testing.T, keychain authn.Keychain, base http.RoundTripper) *Handler {
	t.Helper()
	return New(
		WithAuthorizer(allowHostPolicy(t, testUpstreamHost, "manifest:read", "manifest:write")),
		WithKeychain(keychain),
		WithLogger(log.New(io.Discard, "", 0)),
		WithBaseTransport(base),
	)
}

func TestForwardRefreshesRejectedAuthentication(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			keychain := &rotatingKeychain{}
			upstream := &expiringAuthUpstream{rejectedStatus: status, acceptedPassword: "token-2"}
			h := newAuthRefreshHandler(t, keychain, upstream)

			resp := do(h, http.MethodGet, testUpstreamHost, "/v2/app/manifests/latest")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			if keychain.resolutions != 2 {
				t.Fatalf("keychain resolutions = %d, want 2", keychain.resolutions)
			}
			if upstream.attempts != 2 {
				t.Fatalf("upstream attempts = %d, want 2", upstream.attempts)
			}

			resp = do(h, http.MethodGet, testUpstreamHost, "/v2/app/manifests/latest")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("cached refreshed auth status = %d, want 200", resp.StatusCode)
			}
			if keychain.resolutions != 2 {
				t.Fatalf("keychain resolutions after cache hit = %d, want 2", keychain.resolutions)
			}
		})
	}
}

func TestForwardRetriesRejectedAuthenticationOnlyOnce(t *testing.T) {
	keychain := &rotatingKeychain{}
	upstream := &expiringAuthUpstream{rejectedStatus: http.StatusForbidden, acceptedPassword: "never"}
	h := newAuthRefreshHandler(t, keychain, upstream)

	resp := do(h, http.MethodGet, testUpstreamHost, "/v2/app/manifests/latest")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	if keychain.resolutions != 2 {
		t.Fatalf("keychain resolutions = %d, want 2", keychain.resolutions)
	}
	if upstream.attempts != 2 {
		t.Fatalf("upstream attempts = %d, want 2", upstream.attempts)
	}
}

// TestForwardReplaysOnlyABodyItKept pins the bound on the auth retry: the
// gateway sends a request a second time only when it still has the bytes to send
// (see replay.go), and never resends a body it merely streamed.
func TestForwardReplaysOnlyABodyItKept(t *testing.T) {
	t.Run("kept", func(t *testing.T) {
		keychain := &rotatingKeychain{}
		upstream := &expiringAuthUpstream{rejectedStatus: http.StatusForbidden, acceptedPassword: "token-2"}
		h := newAuthRefreshHandler(t, keychain, upstream)

		resp := doBody(h, http.MethodPut, testUpstreamHost, "/v2/app/manifests/latest", `{"schemaVersion":2}`)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		if upstream.attempts != 2 {
			t.Fatalf("upstream attempts = %d, want 2", upstream.attempts)
		}
	})

	t.Run("streamed", func(t *testing.T) {
		keychain := &rotatingKeychain{}
		upstream := &expiringAuthUpstream{rejectedStatus: http.StatusForbidden, acceptedPassword: "token-2"}
		h := newAuthRefreshHandler(t, keychain, upstream)

		resp := doBody(h, http.MethodPut, testUpstreamHost, "/v2/app/manifests/latest", strings.Repeat("x", maxReplayableBody+1))
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.StatusCode)
		}
		if upstream.attempts != 1 {
			t.Fatalf("upstream attempts = %d, want 1", upstream.attempts)
		}

		resp = doBody(h, http.MethodPut, testUpstreamHost, "/v2/app/manifests/latest", "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status with refreshed auth = %d, want 200", resp.StatusCode)
		}
		if keychain.resolutions != 2 {
			t.Fatalf("keychain resolutions = %d, want 2", keychain.resolutions)
		}
	})
}

func TestAuthCacheStaleHandleDoesNotInvalidateReplacement(t *testing.T) {
	cache := authCache{inner: make(map[string]*authEntry)}
	created := 0
	create := func() (http.RoundTripper, error) {
		created++
		return &fakeUpstreamRT{}, nil
	}

	_, stale, err := cache.get("repo|pull", create)
	if err != nil {
		t.Fatal(err)
	}
	cache.invalidate(stale)
	_, replacement, err := cache.get("repo|pull", create)
	if err != nil {
		t.Fatal(err)
	}

	cache.invalidate(stale)
	_, current, err := cache.get("repo|pull", create)
	if err != nil {
		t.Fatal(err)
	}
	if current.entry != replacement.entry {
		t.Fatal("stale handle invalidated the replacement entry")
	}
	if created != 2 {
		t.Fatalf("created %d transports, want 2", created)
	}
}

func TestForwardManifestRead(t *testing.T) {
	up := &fakeUpstreamRT{}
	h := newTestHandler(allowHostPolicy(t, testUpstreamHost, "manifest:read"), up)

	resp := do(h, http.MethodGet, testUpstreamHost, "/v2/app/manifests/latest")
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "schemaVersion") {
		t.Fatalf("unexpected body: %s", body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "image.manifest") {
		t.Fatalf("content-type not forwarded: %q", ct)
	}
	// The upstream request should target the real registry over https.
	var forwarded *http.Request
	for _, r := range up.requests {
		if strings.Contains(r.URL.Path, "/manifests/") {
			forwarded = r
		}
	}
	if forwarded == nil {
		t.Fatal("manifest request was not forwarded upstream")
	}
	if forwarded.URL.Scheme != "https" || forwarded.URL.Host != testUpstreamHost {
		t.Fatalf("forwarded to %s://%s, want https://%s", forwarded.URL.Scheme, forwarded.URL.Host, testUpstreamHost)
	}
	if forwarded.Header.Get(clientgateway.OriginalHostHeader) != "" {
		t.Fatalf("gateway control header leaked upstream")
	}
}

func TestForwardDeniedByPolicy(t *testing.T) {
	// blob read allowed, manifest read not -> manifest GET denied.
	h := newTestHandler(allowHostPolicy(t, testUpstreamHost, "blob:read"), &fakeUpstreamRT{})
	resp := do(h, http.MethodGet, testUpstreamHost, "/v2/app/manifests/latest")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
}

func TestForwardManifestWriteDeniedWhenOnlyReadAllowed(t *testing.T) {
	h := newTestHandler(allowHostPolicy(t, testUpstreamHost, "manifest:read"), &fakeUpstreamRT{})
	resp := do(h, http.MethodPut, testUpstreamHost, "/v2/app/manifests/latest")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
}

func TestHostNotAllowed(t *testing.T) {
	h := newTestHandler(allowHostPolicy(t, testUpstreamHost, "manifest:read"), &fakeUpstreamRT{})
	resp := do(h, http.MethodGet, "evil.example.com", "/v2/app/manifests/latest")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
}

func TestMissingHostHeader(t *testing.T) {
	h := newTestHandler(allowHostPolicy(t, testUpstreamHost, "manifest:read"), &fakeUpstreamRT{})
	resp := do(h, http.MethodGet, "", "/v2/app/manifests/latest")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestNoAuthorizerDeniesEverything(t *testing.T) {
	// A handler built without WithAuthorizer must fail closed.
	h := New(
		WithKeychain(authn.NewMultiKeychain()),
		WithLogger(log.New(io.Discard, "", 0)),
		WithBaseTransport(&fakeUpstreamRT{}),
	)
	if resp := do(h, http.MethodGet, testUpstreamHost, "/v2/app/manifests/latest"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unconfigured gateway status = %d, want 403", resp.StatusCode)
	}
	if resp := do(h, http.MethodGet, testUpstreamHost, "/v2/"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unconfigured gateway /v2/ status = %d, want 403", resp.StatusCode)
	}
}

func TestAllowAllForwards(t *testing.T) {
	h := newTestHandler(AllowAll(), &fakeUpstreamRT{})
	if resp := do(h, http.MethodGet, testUpstreamHost, "/v2/"); resp.StatusCode != http.StatusOK {
		t.Fatalf("allow-all /v2/ status = %d, want 200", resp.StatusCode)
	}
	if resp := do(h, http.MethodPut, "some.other.registry", "/v2/whatever/manifests/latest"); resp.StatusCode != http.StatusOK {
		t.Fatalf("allow-all manifest write status = %d, want 200 (forwarded)", resp.StatusCode)
	}
}

func TestDefaultRegistryFallback(t *testing.T) {
	// No header, but a default registry is configured and allowed by the policy.
	h := New(
		WithAuthorizer(allowHostPolicy(t, testUpstreamHost, "manifest:read")),
		WithKeychain(authn.NewMultiKeychain()),
		WithLogger(log.New(io.Discard, "", 0)),
		WithBaseTransport(&fakeUpstreamRT{}),
		WithDefaultRegistry(testUpstreamHost),
	)
	resp := do(h, http.MethodGet, "", "/v2/app/manifests/latest")
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body = %s; expected fallback to default registry", resp.StatusCode, body)
	}

	// An explicit header still overrides the default.
	resp = do(h, http.MethodGet, testUpstreamHost, "/v2/app/manifests/latest")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("explicit header status = %d, want 200", resp.StatusCode)
	}
}

func TestDefaultRegistryStillPolicyChecked(t *testing.T) {
	// A default registry that the policy does not allow is still rejected.
	h := New(
		WithAuthorizer(allowHostPolicy(t, "ghcr.io", "manifest:read")),
		WithKeychain(authn.NewMultiKeychain()),
		WithLogger(log.New(io.Discard, "", 0)),
		WithBaseTransport(&fakeUpstreamRT{}),
		WithDefaultRegistry(testUpstreamHost),
	)
	resp := do(h, http.MethodGet, "", "/v2/app/manifests/latest")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (default registry not in policy)", resp.StatusCode)
	}
}

func TestVersionCheckAnonymous(t *testing.T) {
	h := newTestHandler(allowHostPolicy(t, testUpstreamHost, "manifest:read"), &fakeUpstreamRT{})
	resp := do(h, http.MethodGet, testUpstreamHost, "/v2/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Fatalf("missing api version header")
	}
	if resp.Header.Get("WWW-Authenticate") != "" {
		t.Fatalf("version check should not challenge for auth")
	}
}

func TestUnknownEndpoint(t *testing.T) {
	h := newTestHandler(allowHostPolicy(t, testUpstreamHost, "manifest:read", "blob:read"), &fakeUpstreamRT{})
	resp := do(h, http.MethodGet, testUpstreamHost, "/v2/app/whatever")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

func TestForwardBlobUploadRewritesLocation(t *testing.T) {
	h := newTestHandler(allowHostPolicy(t, testUpstreamHost, "blob:write"), &fakeUpstreamRT{})
	resp := do(h, http.MethodPost, testUpstreamHost, "/v2/app/blobs/uploads/")
	if resp.StatusCode != http.StatusAccepted {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	loc := resp.Header.Get("Location")
	// The relative Location must be rewritten to an absolute upstream URL so the
	// client re-routes it through the gateway with the correct original host.
	want := "https://" + testUpstreamHost + "/v2/app/blobs/uploads/upload-id"
	if !strings.HasPrefix(loc, want) {
		t.Fatalf("Location = %q, want prefix %q", loc, want)
	}
	if !strings.Contains(loc, "_state=xyz") {
		t.Fatalf("Location lost query: %q", loc)
	}
}

func TestRewriteLocation(t *testing.T) {
	repo, err := name.NewRepository("registry.example.com/app")
	if err != nil {
		t.Fatal(err)
	}
	got := rewriteLocation("/v2/app/blobs/uploads/id?_state=x", repo)
	if got != "https://registry.example.com/v2/app/blobs/uploads/id?_state=x" {
		t.Fatalf("relative rewrite = %q", got)
	}
	abs := "https://cdn.example.net/blob?sig=abc"
	if rewriteLocation(abs, repo) != abs {
		t.Fatalf("absolute location was rewritten")
	}
	if rewriteLocation("", repo) != "" {
		t.Fatalf("empty location changed")
	}
}

func TestCopyHeaderStripsControlAndAuth(t *testing.T) {
	src := http.Header{}
	src.Set("Accept", "application/json")
	src.Set("Authorization", "Bearer secret")
	src.Set(clientgateway.OriginalHostHeader, "registry.example.com")
	src.Set("Connection", "X-Custom")
	src.Set("X-Custom", "drop-me")
	src.Set("Keep-Alive", "timeout=5")

	dst := http.Header{}
	copyHeader(dst, src)

	if dst.Get("Accept") != "application/json" {
		t.Errorf("Accept not copied")
	}
	if dst.Get("Authorization") != "" {
		t.Errorf("Authorization must be stripped")
	}
	if dst.Get(clientgateway.OriginalHostHeader) != "" {
		t.Errorf("original-host header must be stripped")
	}
	if dst.Get("Keep-Alive") != "" {
		t.Errorf("hop-by-hop Keep-Alive must be stripped")
	}
	if dst.Get("X-Custom") != "" {
		t.Errorf("header named in Connection must be stripped")
	}
}

func TestValidateRedirectTarget(t *testing.T) {
	blocked := []string{
		"https://127.0.0.1/blob",
		"http://10.1.2.3/blob",
		"https://169.254.169.254/latest/meta-data",
		"https://192.168.0.5/blob",
		"https://[::1]/blob",
		"ftp://example.com/blob",
	}
	for _, raw := range blocked {
		u, _ := url.Parse(raw)
		if err := validateRedirectTarget(u); err == nil {
			t.Errorf("validateRedirectTarget(%q) = nil, want error", raw)
		}
	}
	allowed := []string{
		"https://production.cloudflare.docker.com/blob",
		"https://ghcr-blobs.example.net/blob?sig=abc",
		"https://8.8.8.8/blob", // public IP literal is fine
	}
	for _, raw := range allowed {
		u, _ := url.Parse(raw)
		if err := validateRedirectTarget(u); err != nil {
			t.Errorf("validateRedirectTarget(%q) = %v, want nil", raw, err)
		}
	}
}

func TestCheckRedirect(t *testing.T) {
	cdn, _ := http.NewRequest(http.MethodGet, "https://cdn.example.net/blob", nil)
	internal, _ := http.NewRequest(http.MethodGet, "https://169.254.169.254/", nil)

	// Reads may follow a redirect to a public host.
	if err := checkRedirect(http.MethodGet)(cdn, nil); err != nil {
		t.Errorf("GET redirect to public host should be followed: %v", err)
	}
	// Reads must not follow a redirect to a link-local address (SSRF guard).
	if err := checkRedirect(http.MethodGet)(internal, nil); err == nil {
		t.Errorf("GET redirect to link-local address should be refused")
	}
	// Writes never follow redirects; the 3xx is passed back to the client.
	if err := checkRedirect(http.MethodPut)(cdn, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("PUT redirect should return ErrUseLastResponse, got %v", err)
	}
	// Redirect loops are capped.
	via := make([]*http.Request, 10)
	if err := checkRedirect(http.MethodGet)(cdn, via); err == nil || errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("redirect chain of 10 should be stopped, got %v", err)
	}
}

func TestAllowlistUsesResolvedRegistry(t *testing.T) {
	// Client-side HTTP opt-in must not change the gateway's upstream scheme.
	old := registryopts.Insecure()
	registryopts.SetInsecure(true)
	t.Cleanup(func() { registryopts.SetInsecure(old) })
	repo, err := upstreamRepository("myregistry", "app")
	if err != nil || repo.Scheme() != "https" {
		t.Fatalf("upstream %s: scheme %q, err %v", repo, repo.Scheme(), err)
	}
	// A header of "docker.io" resolves to index.docker.io; the policy must be
	// enforced against the resolved registry.
	allowIndex := newTestHandler(allowHostPolicy(t, "index.docker.io", "manifest:read"), &fakeUpstreamRT{})
	if resp := do(allowIndex, http.MethodGet, "docker.io", "/v2/library/ubuntu/manifests/latest"); resp.StatusCode != http.StatusOK {
		t.Fatalf("docker.io should resolve to allowed index.docker.io, got %d", resp.StatusCode)
	}

	// The explicit host header is not a Docker Hub namespace. Check both
	// policy evaluation and the actual upstream used for the request.
	const route = "/v2/app/manifests/latest"
	if resp := do(allowIndex, http.MethodGet, "myregistry", route); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a Docker Hub policy allowed myregistry: %d", resp.StatusCode)
	}
	upstream := &fakeUpstreamRT{}
	policy := allowHostPolicy(t, "myregistry", "manifest:read", "blob:read")
	allowMyReg := newTestHandler(policy, upstream)
	if resp := do(allowMyReg, http.MethodGet, "myregistry", route); resp.StatusCode != http.StatusOK {
		t.Fatalf("explicit registry: got %d", resp.StatusCode)
	}
	if len(upstream.requests) == 0 {
		t.Fatal("no upstream request")
	}
	for _, req := range upstream.requests {
		if req.URL.Host != "myregistry" || req.URL.Scheme != "https" {
			t.Errorf("expected https://myregistry, got %s", req.URL)
		}
	}
	if got := upstream.requests[len(upstream.requests)-1].URL.Path; got != route {
		t.Errorf("upstream path = %q", got)
	}
	if !allowMyReg.mountSourceReadable(policy, "myregistry", "team/base") || allowMyReg.mountSourceReadable(policy, "index.docker.io", "team/base") {
		t.Error("mount source did not use the explicit registry")
	}
}
