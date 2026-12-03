package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// roundTripFunc lets tests answer HTTP requests without a listening socket.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func httpResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// hermeticOIDC clears every ambient credential source and stubs out the
// providers that would touch the network or the real filesystem, so each test
// opts into exactly the sources it exercises.
func hermeticOIDC(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"SIGSTORE_ID_TOKEN",
		"ACTIONS_ID_TOKEN_REQUEST_URL",
		"ACTIONS_ID_TOKEN_REQUEST_TOKEN",
		"GOOGLE_SERVICE_ACCOUNT_NAME",
		"RULES_IMG_COSIGN_OIDC_PROVIDER",
		"RULES_IMG_COSIGN_OIDC_DISABLE_AMBIENT_PROVIDERS",
	} {
		t.Setenv(name, "")
	}
	saved := struct {
		client      *http.Client
		path        string
		onGCE       func(context.Context) bool
		idToken     func(context.Context, string) (string, error)
		impersonate func(context.Context, string, string) (string, error)
		delay       time.Duration
	}{oidcHTTPClient, filesystemTokenPath, onGCE, googleIDToken, googleImpersonatedIDToken, githubRetryDelay}
	t.Cleanup(func() {
		oidcHTTPClient, filesystemTokenPath, onGCE = saved.client, saved.path, saved.onGCE
		googleIDToken, googleImpersonatedIDToken = saved.idToken, saved.impersonate
		githubRetryDelay = saved.delay
	})
	githubRetryDelay = 0
	oidcHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected HTTP request to %s", r.URL)
		return nil, errors.New("unexpected request")
	})}
	filesystemTokenPath = filepath.Join(t.TempDir(), "absent-oidc-token")
	onGCE = func(context.Context) bool { return false }
	googleIDToken = func(context.Context, string) (string, error) {
		t.Error("unexpected google-workload-identity call")
		return "", errors.New("unexpected")
	}
	googleImpersonatedIDToken = func(context.Context, string, string) (string, error) {
		t.Error("unexpected google-impersonate call")
		return "", errors.New("unexpected")
	}
}

// fakeGitHub serves GitHub Actions token requests, checking the request shape.
func fakeGitHub(t *testing.T, responses ...func() (*http.Response, error)) *atomic.Int32 {
	t.Helper()
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "https://token.actions.example/token?api-version=2.0")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "request-token")
	var calls atomic.Int32
	oidcHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		n := int(calls.Add(1))
		if r.URL.Host != "token.actions.example" || r.URL.Path != "/token" {
			t.Errorf("request to %s, want the ACTIONS_ID_TOKEN_REQUEST_URL endpoint", r.URL)
		}
		if got := r.URL.Query().Get("audience"); got != "sigstore" {
			t.Errorf("audience = %q, want sigstore", got)
		}
		if got := r.URL.Query().Get("api-version"); got != "2.0" {
			t.Errorf("api-version = %q, want the original query to be kept", got)
		}
		if got := r.Header.Values("Authorization"); len(got) != 1 || got[0] != "bearer request-token" {
			t.Errorf("Authorization = %q, want one bearer request-token header", got)
		}
		if n > len(responses) {
			t.Errorf("unexpected request #%d", n)
			return nil, errors.New("unexpected request")
		}
		return responses[n-1]()
	})}
	return &calls
}

func ok(body string) func() (*http.Response, error) {
	return func() (*http.Response, error) { return httpResponse(http.StatusOK, body), nil }
}

func status(code int) func() (*http.Response, error) {
	return func() (*http.Response, error) { return httpResponse(code, `{"message":"nope"}`), nil }
}

func mustToken(t *testing.T, opts oidcOptions, want string) {
	t.Helper()
	got, err := obtainIdentityToken(context.Background(), opts)
	if err != nil {
		t.Fatalf("obtainIdentityToken: %v", err)
	}
	if got != want {
		t.Fatalf("token = %q, want %q", got, want)
	}
}

func TestIdentityTokenFlagAndEnv(t *testing.T) {
	hermeticOIDC(t)
	mustToken(t, oidcOptions{identityToken: "literal-token"}, "literal-token")

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("token-from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustToken(t, oidcOptions{identityToken: tokenFile}, "token-from-file")

	t.Setenv("SIGSTORE_ID_TOKEN", "env-token")
	mustToken(t, oidcOptions{}, "env-token")
	// The flag beats the environment.
	mustToken(t, oidcOptions{identityToken: "flag-token"}, "flag-token")
	t.Setenv("SIGSTORE_ID_TOKEN", tokenFile)
	mustToken(t, oidcOptions{}, "token-from-file")
}

func TestNoTokenSource(t *testing.T) {
	hermeticOIDC(t)
	mustToken(t, oidcOptions{}, "")
}

func TestGitHubActionsAmbient(t *testing.T) {
	hermeticOIDC(t)
	calls := fakeGitHub(t, ok(`{"value":"gh-token"}`))
	mustToken(t, oidcOptions{}, "gh-token")
	if calls.Load() != 1 {
		t.Fatalf("got %d requests, want 1", calls.Load())
	}
}

func TestSigstoreIDTokenBeatsAmbient(t *testing.T) {
	hermeticOIDC(t)
	calls := fakeGitHub(t)
	t.Setenv("SIGSTORE_ID_TOKEN", "env-token")
	mustToken(t, oidcOptions{}, "env-token")
	if calls.Load() != 0 {
		t.Fatalf("GitHub was queried despite $SIGSTORE_ID_TOKEN")
	}
}

func TestExplicitProviderBeatsSigstoreIDToken(t *testing.T) {
	hermeticOIDC(t)
	fakeGitHub(t, ok(`{"value":"gh-token"}`))
	t.Setenv("SIGSTORE_ID_TOKEN", "env-token")
	mustToken(t, oidcOptions{provider: providerGitHubActions}, "gh-token")
	mustToken(t, oidcOptions{provider: providerEnvVar}, "env-token")
}

func TestGitHubActionsRetriesTransientErrors(t *testing.T) {
	hermeticOIDC(t)
	calls := fakeGitHub(t,
		func() (*http.Response, error) { return nil, errors.New("connection reset") },
		status(http.StatusBadGateway),
		ok(`{"value":"gh-token"}`),
	)
	mustToken(t, oidcOptions{}, "gh-token")
	if calls.Load() != 3 {
		t.Fatalf("got %d requests, want 3", calls.Load())
	}
}

func TestGitHubActionsGivesUp(t *testing.T) {
	hermeticOIDC(t)
	calls := fakeGitHub(t, status(http.StatusForbidden))
	_, err := obtainIdentityToken(context.Background(), oidcOptions{})
	if err == nil || !strings.Contains(err.Error(), "github-actions") || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v, want a github-actions error quoting the response body", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("got %d requests, want 1 (403 is not transient)", calls.Load())
	}

	hermeticOIDC(t)
	fakeGitHub(t, status(500), status(500), status(500))
	if _, err := obtainIdentityToken(context.Background(), oidcOptions{}); err == nil {
		t.Fatal("expected an error after exhausting retries")
	}
}

func TestGitHubActionsBadResponses(t *testing.T) {
	for name, body := range map[string]string{"empty value": `{"value":""}`, "not json": `<html>`} {
		t.Run(name, func(t *testing.T) {
			hermeticOIDC(t)
			fakeGitHub(t, ok(body))
			if _, err := obtainIdentityToken(context.Background(), oidcOptions{provider: providerGitHubActions}); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestAmbientFallsThroughOnError(t *testing.T) {
	hermeticOIDC(t)
	fakeGitHub(t, status(http.StatusForbidden))
	if err := os.WriteFile(filesystemTokenPath, []byte("fs-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustToken(t, oidcOptions{}, "fs-token")
}

func TestFilesystemProvider(t *testing.T) {
	hermeticOIDC(t)
	if err := os.WriteFile(filesystemTokenPath, []byte("fs-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustToken(t, oidcOptions{}, "fs-token")
	mustToken(t, oidcOptions{provider: providerFilesystem}, "fs-token")
}

func TestGoogleWorkloadIdentity(t *testing.T) {
	hermeticOIDC(t)
	onGCE = func(context.Context) bool { return true }
	googleIDToken = func(_ context.Context, audience string) (string, error) {
		if audience != "sigstore" {
			t.Errorf("audience = %q, want sigstore", audience)
		}
		return "gce-token", nil
	}
	mustToken(t, oidcOptions{}, "gce-token")
}

func TestGoogleImpersonate(t *testing.T) {
	hermeticOIDC(t)
	t.Setenv("GOOGLE_SERVICE_ACCOUNT_NAME", "signer@project.iam.gserviceaccount.com")
	googleImpersonatedIDToken = func(_ context.Context, target, audience string) (string, error) {
		if target != "signer@project.iam.gserviceaccount.com" || audience != "sigstore" {
			t.Errorf("impersonate(%q, %q)", target, audience)
		}
		return "impersonated-token", nil
	}
	mustToken(t, oidcOptions{}, "impersonated-token")
	mustToken(t, oidcOptions{provider: providerGoogleImpersonate}, "impersonated-token")
}

func TestAwaitTokenHonorsContext(t *testing.T) {
	tok, err := awaitToken(context.Background(), func() (string, error) { return "tok", nil })
	if err != nil || tok != "tok" {
		t.Fatalf("awaitToken = %q, %v; want tok, nil", tok, err)
	}
	wantErr := errors.New("boom")
	if _, err := awaitToken(context.Background(), func() (string, error) { return "", wantErr }); !errors.Is(err, wantErr) {
		t.Fatalf("awaitToken error = %v, want %v", err, wantErr)
	}

	// A fetch that ignores its context (like the Google token sources) must
	// not outlast the deadline.
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err = awaitToken(ctx, func() (string, error) {
		<-release
		return "late", nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("awaitToken on a stalled fetch = %v, want %v", err, context.DeadlineExceeded)
	}
}

func TestGitHubPreferredOverGoogle(t *testing.T) {
	hermeticOIDC(t)
	fakeGitHub(t, ok(`{"value":"gh-token"}`))
	onGCE = func(context.Context) bool { return true }
	mustToken(t, oidcOptions{}, "gh-token")
}

func TestExplicitProviderSkipsOthers(t *testing.T) {
	hermeticOIDC(t)
	fakeGitHub(t) // enabled, but must not be queried
	_, err := obtainIdentityToken(context.Background(), oidcOptions{provider: providerGoogleImpersonate})
	if err == nil || !strings.Contains(err.Error(), "GOOGLE_SERVICE_ACCOUNT_NAME") {
		t.Fatalf("err = %v, want the google-impersonate error", err)
	}
}

func TestDisableAmbientProviders(t *testing.T) {
	hermeticOIDC(t)
	fakeGitHub(t)
	mustToken(t, oidcOptions{disableAmbient: true}, "")
	t.Setenv("SIGSTORE_ID_TOKEN", "env-token")
	mustToken(t, oidcOptions{disableAmbient: true}, "env-token")
}

func TestResolveOIDCOptions(t *testing.T) {
	hermeticOIDC(t)
	if _, err := resolveOIDCOptions("", "bogus", false, nil); err == nil {
		t.Error("expected an error for an unknown --oidc-provider")
	}
	if _, err := resolveOIDCOptions("", providerGitHubActions, true, nil); err == nil {
		t.Error("expected an error for --oidc-provider with --oidc-disable-ambient-providers")
	}

	t.Setenv("RULES_IMG_COSIGN_OIDC_PROVIDER", providerFilesystem)
	t.Setenv("RULES_IMG_COSIGN_OIDC_DISABLE_AMBIENT_PROVIDERS", "false")
	opts, err := resolveOIDCOptions("", "", false, nil)
	if err != nil || opts.provider != providerFilesystem {
		t.Fatalf("opts = %+v, %v; want the provider from the environment", opts, err)
	}
	opts, err = resolveOIDCOptions("", providerGitHubActions, false, nil)
	if err != nil || opts.provider != providerGitHubActions {
		t.Fatalf("opts = %+v, %v; want the flag to beat the environment", opts, err)
	}

	t.Setenv("RULES_IMG_COSIGN_OIDC_PROVIDER", "")
	t.Setenv("RULES_IMG_COSIGN_OIDC_DISABLE_AMBIENT_PROVIDERS", "true")
	opts, err = resolveOIDCOptions("", "", false, nil)
	if err != nil || !opts.disableAmbient {
		t.Fatalf("opts = %+v, %v; want ambient providers disabled by the environment", opts, err)
	}
	opts, err = resolveOIDCOptions("", "", false, map[string]bool{"oidc-disable-ambient-providers": true})
	if err != nil || opts.disableAmbient {
		t.Fatalf("opts = %+v, %v; want an explicit --oidc-disable-ambient-providers=false to win", opts, err)
	}
	t.Setenv("RULES_IMG_COSIGN_OIDC_DISABLE_AMBIENT_PROVIDERS", "maybe")
	if _, err := resolveOIDCOptions("", "", false, nil); err == nil {
		t.Error("expected an error for a non-boolean environment value")
	}
}

func TestKeylessWithoutTokenFails(t *testing.T) {
	hermeticOIDC(t)
	_, err := newSigner([]string{"--oidc-disable-ambient-providers"})
	if err == nil || !strings.Contains(err.Error(), "keyless signing requires an OIDC token") {
		t.Fatalf("err = %v, want the missing-token error", err)
	}
}

func TestHTTP1Client(t *testing.T) {
	c := http1Client(&http.Client{})
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.Protocols == nil || !tr.Protocols.HTTP1() || tr.Protocols.HTTP2() {
		t.Fatalf("transport protocols = %v, want HTTP/1 only", tr.Protocols)
	}
	if tr == http.DefaultTransport {
		t.Fatal("http.DefaultTransport was modified instead of cloned")
	}
	custom := &http.Client{Transport: roundTripFunc(nil)}
	if http1Client(custom) != custom {
		t.Fatal("custom RoundTripper should be left alone")
	}
}
