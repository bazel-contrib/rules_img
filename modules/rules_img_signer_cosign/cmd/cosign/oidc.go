package main

// Ambient OIDC credential providers for keyless signing.
//
// When no identity token is passed explicitly, `cosign sign` asks a list of
// "ambient" providers (github.com/sigstore/cosign/v3/pkg/providers) for a
// token with the "sigstore" audience, so CI jobs need no extra setup. This file
// reimplements the providers that make sense for a headless plugin, under the
// same names and in the same order as upstream, without depending on the cosign
// module itself. The upstream spiffe and buildkite-agent providers are not
// implemented: each would pull in a large client library for little benefit.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	"google.golang.org/api/idtoken"
	"google.golang.org/api/impersonate"
)

const (
	// sigstoreAudience is the audience Fulcio expects in identity tokens.
	sigstoreAudience = "sigstore"

	providerGitHubActions          = "github-actions"
	providerEnvVar                 = "envvar"
	providerFilesystem             = "filesystem"
	providerGoogleWorkloadIdentity = "google-workload-identity"
	providerGoogleImpersonate      = "google-impersonate"

	// oidcTokenTimeout bounds the time spent obtaining an ambient token.
	oidcTokenTimeout = time.Minute
	// githubMaxAttempts matches upstream cosign's retry count.
	githubMaxAttempts = 3
	// maxErrorBodyBytes limits how much of a failed response body is quoted.
	maxErrorBodyBytes = 256
)

// Variables (instead of constants and direct calls) so tests can replace them
// without touching the network or the filesystem.
var (
	// oidcHTTPClient is used by the github-actions provider.
	oidcHTTPClient = http.DefaultClient
	// filesystemTokenPath is where the filesystem provider reads a token
	// (upstream cosign's FilesystemTokenPath), e.g. a projected Kubernetes
	// service account token.
	filesystemTokenPath = "/var/run/sigstore/cosign/oidc-token"
	// githubRetryDelay is the pause between failed GitHub token requests.
	githubRetryDelay = time.Second
	// onGCE reports whether we're running on Google Compute Engine (including
	// GKE and Cloud Run). Off GCE it returns after at most ~2s.
	onGCE = metadata.OnGCEWithContext
	// googleIDToken fetches an ID token with the Application Default
	// Credentials (on GCE: the metadata server's attached service account).
	googleIDToken = func(ctx context.Context, audience string) (string, error) {
		ts, err := idtoken.NewTokenSource(ctx, audience)
		if err != nil {
			return "", err
		}
		return awaitToken(ctx, func() (string, error) {
			tok, err := ts.Token()
			if err != nil {
				return "", err
			}
			return tok.AccessToken, nil
		})
	}
	// googleImpersonatedIDToken fetches an ID token for target by
	// impersonating it with the Application Default Credentials.
	googleImpersonatedIDToken = func(ctx context.Context, target, audience string) (string, error) {
		ts, err := impersonate.IDTokenSource(ctx, impersonate.IDTokenConfig{
			Audience:        audience,
			TargetPrincipal: target,
			IncludeEmail:    true,
		})
		if err != nil {
			return "", err
		}
		return awaitToken(ctx, func() (string, error) {
			tok, err := ts.Token()
			if err != nil {
				return "", err
			}
			return tok.AccessToken, nil
		})
	}
)

// awaitToken runs fetch, but returns ctx.Err() as soon as ctx is done.
// oauth2.TokenSource.Token takes no context, and the Google token sources
// build their requests without one (impersonate's IAM generateIdToken call
// uses http.NewRequest), so the oidcTokenTimeout deadline wouldn't otherwise
// reach them. On timeout fetch keeps running in the background; the plugin is
// a short-lived process, so it's abandoned rather than cancelled.
func awaitToken(ctx context.Context, fetch func() (string, error)) (string, error) {
	type result struct {
		tok string
		err error
	}
	done := make(chan result, 1)
	go func() {
		tok, err := fetch()
		done <- result{tok, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-done:
		return r.tok, r.err
	}
}

// oidcProvider obtains an identity token from the environment.
type oidcProvider struct {
	name string
	// enabled reports whether the provider's credentials appear to be
	// available. It's only consulted during automatic detection.
	enabled func(ctx context.Context) bool
	provide func(ctx context.Context, audience string) (string, error)
}

// oidcProviders lists the providers in the order upstream cosign tries them.
// GitHub comes first: a self-hosted GitHub runner may also run on GCE, and
// GitHub credentials should win there.
func oidcProviders() []oidcProvider {
	return []oidcProvider{
		{name: providerGitHubActions, enabled: githubActionsEnabled, provide: githubActionsToken},
		{name: providerEnvVar, enabled: envVarEnabled, provide: envVarToken},
		{name: providerFilesystem, enabled: filesystemEnabled, provide: filesystemToken},
		{name: providerGoogleWorkloadIdentity, enabled: onGCE, provide: googleIDToken},
		{name: providerGoogleImpersonate, enabled: googleImpersonateEnabled, provide: googleImpersonateToken},
	}
}

func oidcProviderNames() []string {
	var names []string
	for _, p := range oidcProviders() {
		names = append(names, p.name)
	}
	return names
}

// oidcOptions selects how the keyless identity token is obtained.
type oidcOptions struct {
	// identityToken is the --identity-token value: a token or a token file.
	identityToken string
	// provider is --oidc-provider: when set, only this provider is used.
	provider string
	// disableAmbient is --oidc-disable-ambient-providers.
	disableAmbient bool
}

// resolveOIDCOptions applies the RULES_IMG_COSIGN_* environment fallbacks for
// flags not set on the command line.
func resolveOIDCOptions(identityToken, provider string, disableAmbient bool, setFlags map[string]bool) (oidcOptions, error) {
	opts := oidcOptions{
		identityToken:  identityToken,
		provider:       envOr(provider, "RULES_IMG_COSIGN_OIDC_PROVIDER"),
		disableAmbient: disableAmbient,
	}
	if !setFlags["oidc-disable-ambient-providers"] {
		if e := os.Getenv("RULES_IMG_COSIGN_OIDC_DISABLE_AMBIENT_PROVIDERS"); e != "" {
			v, err := strconv.ParseBool(e)
			if err != nil {
				return oidcOptions{}, fmt.Errorf("invalid $RULES_IMG_COSIGN_OIDC_DISABLE_AMBIENT_PROVIDERS %q: %w", e, err)
			}
			opts.disableAmbient = v
		}
	}
	if opts.provider != "" {
		if opts.disableAmbient {
			return oidcOptions{}, fmt.Errorf("--oidc-provider=%s conflicts with --oidc-disable-ambient-providers", opts.provider)
		}
		if _, ok := lookupOIDCProvider(opts.provider); !ok {
			return oidcOptions{}, fmt.Errorf("unknown --oidc-provider %q (want one of %s)", opts.provider, strings.Join(oidcProviderNames(), ", "))
		}
	}
	return opts, nil
}

func lookupOIDCProvider(name string) (oidcProvider, bool) {
	for _, p := range oidcProviders() {
		if p.name == name {
			return p, true
		}
	}
	return oidcProvider{}, false
}

// obtainIdentityToken returns the identity token for keyless signing, trying in
// order:
//
//  1. --identity-token (a token or a path to a file containing one)
//  2. the provider named by --oidc-provider, if set (and nothing else)
//  3. $SIGSTORE_ID_TOKEN (a token or a path to a file containing one)
//  4. unless --oidc-disable-ambient-providers: every enabled ambient provider,
//     in upstream cosign's order, until one returns a token
//
// It returns "" (and no error) when no source is available.
func obtainIdentityToken(ctx context.Context, opts oidcOptions) (string, error) {
	if opts.identityToken != "" {
		return readTokenOrFile(opts.identityToken)
	}
	ctx, cancel := context.WithTimeout(ctx, oidcTokenTimeout)
	defer cancel()
	if opts.provider != "" {
		p, ok := lookupOIDCProvider(opts.provider)
		if !ok {
			return "", fmt.Errorf("unknown --oidc-provider %q", opts.provider)
		}
		tok, err := p.provide(ctx, sigstoreAudience)
		if err != nil {
			return "", fmt.Errorf("fetching OIDC token from provider %s: %w", p.name, err)
		}
		if tok == "" {
			return "", fmt.Errorf("provider %s returned an empty OIDC token", p.name)
		}
		return tok, nil
	}
	if env := os.Getenv("SIGSTORE_ID_TOKEN"); env != "" {
		return readTokenOrFile(env)
	}
	if opts.disableAmbient {
		return "", nil
	}
	var errs []error
	for _, p := range oidcProviders() {
		if !p.enabled(ctx) {
			continue
		}
		tok, err := p.provide(ctx, sigstoreAudience)
		if err == nil && tok == "" {
			err = errors.New("empty token")
		}
		if err == nil {
			return tok, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", p.name, err))
	}
	if len(errs) > 0 {
		return "", fmt.Errorf("fetching ambient OIDC credentials: %w", errors.Join(errs...))
	}
	return "", nil
}

// readTokenOrFile returns tok, or the contents of the file it names. Like
// cosign, --identity-token and $SIGSTORE_ID_TOKEN accept either.
func readTokenOrFile(tok string) (string, error) {
	if info, err := os.Stat(tok); err == nil && !info.IsDir() {
		data, err := os.ReadFile(tok)
		if err != nil {
			return "", fmt.Errorf("reading identity token file %q: %w", tok, err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	return strings.TrimSpace(tok), nil
}

// github-actions: the GitHub Actions OIDC token endpoint, available to jobs
// with `permissions: id-token: write`.

func githubActionsEnabled(context.Context) bool {
	return os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN") != "" && os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL") != ""
}

func githubActionsToken(ctx context.Context, audience string) (string, error) {
	requestURL := os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL")
	requestToken := os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN")
	if requestURL == "" || requestToken == "" {
		return "", errors.New("$ACTIONS_ID_TOKEN_REQUEST_URL and $ACTIONS_ID_TOKEN_REQUEST_TOKEN must be set (does the workflow job have `permissions: id-token: write`?)")
	}
	u, err := url.Parse(requestURL)
	if err != nil {
		return "", fmt.Errorf("parsing $ACTIONS_ID_TOKEN_REQUEST_URL: %w", err)
	}
	q := u.Query()
	q.Set("audience", audience)
	u.RawQuery = q.Encode()

	client := oidcHTTPClient
	for attempt := 1; ; attempt++ {
		tok, retry, err := githubActionsRequest(ctx, client, u.String(), requestToken)
		if err == nil {
			return tok, nil
		}
		if !retry || attempt == githubMaxAttempts {
			return "", err
		}
		// Some proxies reject HTTP/2; retrying with the same client would just
		// use HTTP/2 again.
		if strings.Contains(err.Error(), "HTTP_1_1_REQUIRED") {
			client = http1Client(client)
		}
		fmt.Fprintf(os.Stderr, "cosign-plugin: error fetching GitHub Actions OIDC token (will retry): %v\n", err)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(githubRetryDelay):
		}
	}
}

// http1Client returns a copy of client restricted to HTTP/1.1. Clients with a
// custom (non-*http.Transport) RoundTripper are returned unchanged.
func http1Client(client *http.Client) *http.Client {
	base, ok := client.Transport.(*http.Transport)
	if client.Transport == nil {
		base, ok = http.DefaultTransport.(*http.Transport)
	}
	if !ok {
		return client
	}
	t := base.Clone()
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	c := *client
	c.Transport = t
	return &c
}

// githubActionsRequest performs one token request. retry reports whether the
// failure is transient.
func githubActionsRequest(ctx context.Context, client *http.Client, requestURL, requestToken string) (token string, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Authorization", "bearer "+requestToken)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", ctx.Err() == nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		transient := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return "", transient, fmt.Errorf("GitHub Actions OIDC token request failed with status %s: %q", resp.Status, strings.TrimSpace(string(body)))
	}
	var payload struct {
		Value string `json:"value"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", false, fmt.Errorf("invalid GitHub Actions OIDC token response: %w", err)
	}
	if payload.Value == "" {
		return "", false, errors.New("GitHub Actions OIDC token response has no value")
	}
	return payload.Value, false, nil
}

// envvar: $SIGSTORE_ID_TOKEN. In automatic detection it's already consulted
// before the ambient providers; it's listed so --oidc-provider=envvar works as
// in cosign.

func envVarEnabled(context.Context) bool { return os.Getenv("SIGSTORE_ID_TOKEN") != "" }

func envVarToken(context.Context, string) (string, error) {
	env := os.Getenv("SIGSTORE_ID_TOKEN")
	if env == "" {
		return "", errors.New("$SIGSTORE_ID_TOKEN is not set")
	}
	return readTokenOrFile(env)
}

// filesystem: a token file at a well-known path.

func filesystemEnabled(context.Context) bool {
	info, err := os.Stat(filesystemTokenPath)
	return err == nil && !info.IsDir()
}

func filesystemToken(context.Context, string) (string, error) {
	data, err := os.ReadFile(filesystemTokenPath)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// google-impersonate: impersonate the service account named by
// $GOOGLE_SERVICE_ACCOUNT_NAME using the Application Default Credentials.

func googleImpersonateEnabled(context.Context) bool {
	return os.Getenv("GOOGLE_SERVICE_ACCOUNT_NAME") != ""
}

func googleImpersonateToken(ctx context.Context, audience string) (string, error) {
	target := os.Getenv("GOOGLE_SERVICE_ACCOUNT_NAME")
	if target == "" {
		return "", errors.New("$GOOGLE_SERVICE_ACCOUNT_NAME is not set")
	}
	return googleImpersonatedIDToken(ctx, target, audience)
}

// checkTokenExpiry fails if token is a JWT whose "exp" claim is not after now.
// Fulcio rejects an expired token with only a generic "There was an error
// processing the identity token", so this names the actual problem first. A
// typical cause is a short-lived CI token (e.g. GitHub Actions') minted into
// $SIGSTORE_ID_TOKEN before a build that ran longer than the token's lifetime.
//
// The claims are decoded without verifying the signature: this is only a
// diagnostic, Fulcio still verifies the token. Tokens that aren't JWTs or carry
// no "exp" are left for Fulcio to judge.
func checkTokenExpiry(token string, now time.Time) error {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil
	}
	var claims struct {
		Issuer   string      `json:"iss"`
		IssuedAt json.Number `json:"iat"`
		Expiry   json.Number `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil
	}
	exp, err := claims.Expiry.Float64()
	if err != nil {
		return nil
	}
	expiry := time.Unix(int64(exp), 0)
	if now.Before(expiry) {
		return nil
	}
	var b strings.Builder
	b.WriteString("the OIDC identity token")
	if claims.Issuer != "" {
		fmt.Fprintf(&b, " from %s", claims.Issuer)
	}
	fmt.Fprintf(&b, " expired at %s (%s ago)", expiry.UTC().Format(time.RFC3339), now.Sub(expiry).Truncate(time.Second))
	if iat, err := claims.IssuedAt.Float64(); err == nil && iat > 0 && iat < exp {
		fmt.Fprintf(&b, "; it was only valid for %s after being issued", expiry.Sub(time.Unix(int64(iat), 0)))
	}
	b.WriteString(". Obtain the token right before signing rather than before the build")
	if githubActionsEnabled(context.Background()) {
		b.WriteString(", or leave --identity-token and $SIGSTORE_ID_TOKEN unset so the github-actions provider fetches a fresh one at signing time")
	}
	return errors.New(b.String())
}
