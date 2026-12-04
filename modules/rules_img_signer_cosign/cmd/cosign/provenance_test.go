package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bazel-contrib/rules_img_signer_cosign/pkg/signerapi"
)

// fakeJWT returns an (unsigned) JWT with the given claims.
func fakeJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc(payload) + "." + enc([]byte("signature"))
}

// githubActionsClaims are the claims of the token of a job of a workflow
// pushed to main of octo-org/octo-repo.
func githubActionsClaims() map[string]any {
	return map[string]any{
		"iss":                   "https://token.actions.githubusercontent.com",
		"aud":                   "sigstore",
		"sub":                   "repo:octo-org/octo-repo:ref:refs/heads/main",
		"ref":                   "refs/heads/main",
		"ref_type":              "branch",
		"sha":                   "8d4c5b0d6a4b2e2fb1c0e7f0a3d9b7c6e5f4a3b2",
		"repository":            "octo-org/octo-repo",
		"repository_id":         "123456789",
		"repository_owner":      "octo-org",
		"repository_owner_id":   "987654",
		"repository_visibility": "public",
		"run_id":                "4242424242",
		"run_number":            "17",
		"run_attempt":           "2",
		"actor":                 "octocat",
		"workflow":              "Release",
		"workflow_ref":          "octo-org/octo-repo/.github/workflows/release.yml@refs/heads/main",
		"workflow_sha":          "8d4c5b0d6a4b2e2fb1c0e7f0a3d9b7c6e5f4a3b2",
		"job_workflow_ref":      "octo-org/octo-repo/.github/workflows/release.yml@refs/heads/main",
		"job_workflow_sha":      "8d4c5b0d6a4b2e2fb1c0e7f0a3d9b7c6e5f4a3b2",
		"event_name":            "push",
		"runner_environment":    "github-hosted",
	}
}

// compactJSON compacts a golden JSON document for comparison.
func compactJSON(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(s)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestGitHubProvenance checks the predicate against the one
// actions/attest-build-provenance generates for the same claims.
func TestGitHubProvenance(t *testing.T) {
	got, err := githubProvenance(fakeJWT(t, githubActionsClaims()), nil)
	if err != nil {
		t.Fatalf("githubProvenance: %v", err)
	}
	want := compactJSON(t, `{
		"buildDefinition": {
			"buildType": "https://actions.github.io/buildtypes/workflow/v1",
			"externalParameters": {
				"workflow": {
					"ref": "refs/heads/main",
					"repository": "https://github.com/octo-org/octo-repo",
					"path": ".github/workflows/release.yml"
				}
			},
			"internalParameters": {
				"github": {
					"event_name": "push",
					"repository_id": "123456789",
					"repository_owner_id": "987654",
					"runner_environment": "github-hosted"
				}
			},
			"resolvedDependencies": [{
				"uri": "git+https://github.com/octo-org/octo-repo@refs/heads/main",
				"digest": {"gitCommit": "8d4c5b0d6a4b2e2fb1c0e7f0a3d9b7c6e5f4a3b2"}
			}]
		},
		"runDetails": {
			"builder": {"id": "https://github.com/octo-org/octo-repo/.github/workflows/release.yml@refs/heads/main"},
			"metadata": {"invocationId": "https://github.com/octo-org/octo-repo/actions/runs/4242424242/attempts/2"}
		}
	}`)
	if string(got) != want {
		t.Errorf("provenance =\n%s\nwant\n%s", got, want)
	}
}

// TestGitHubProvenanceReusableWorkflow checks the provenance a job of a reusable
// workflow makes: the builder is the reusable workflow (job_workflow_ref, the
// certificate's SAN), while the source and the workflow parameters are the
// caller's.
func TestGitHubProvenanceReusableWorkflow(t *testing.T) {
	claims := githubActionsClaims()
	claims["event_name"] = "release"
	claims["ref"] = "refs/tags/v1.2.3"
	claims["workflow_ref"] = "octo-org/octo-repo/.github/workflows/release.yml@refs/tags/v1.2.3"
	claims["job_workflow_ref"] = "octo-org/signing/.github/workflows/sign.yml@refs/tags/v1.0.0"
	claims["job_workflow_sha"] = "0123456789abcdef0123456789abcdef01234567"

	raw, err := githubProvenance(fakeJWT(t, claims), nil)
	if err != nil {
		t.Fatalf("githubProvenance: %v", err)
	}
	var p slsaProvenance
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if got, want := p.RunDetails.Builder.ID, "https://github.com/octo-org/signing/.github/workflows/sign.yml@refs/tags/v1.0.0"; got != want {
		t.Errorf("builder.id = %q, want the reusable workflow %q", got, want)
	}
	workflow := p.BuildDefinition.ExternalParameters.Workflow
	if workflow.Repository != "https://github.com/octo-org/octo-repo" || workflow.Path != ".github/workflows/release.yml" || workflow.Ref != "refs/tags/v1.2.3" {
		t.Errorf("externalParameters.workflow = %+v, want the caller's workflow", workflow)
	}
	source := p.BuildDefinition.ResolvedDependencies[0]
	if source.URI != "git+https://github.com/octo-org/octo-repo@refs/tags/v1.2.3" || source.Digest["gitCommit"] != claims["sha"] {
		t.Errorf("resolvedDependencies[0] = %+v, want the caller's commit", source)
	}
	if got := p.BuildDefinition.InternalParameters.GitHub.EventName; got != "release" {
		t.Errorf("event_name = %q, want release", got)
	}
}

func TestGitHubServerURL(t *testing.T) {
	for issuer, want := range map[string]string{
		"https://token.actions.githubusercontent.com":            "https://github.com",
		"https://token.actions.githubusercontent.com/octo-ent":   "https://github.com",
		"https://token.actions.octocorp.ghe.com":                 "https://octocorp.ghe.com",
		"https://token.actions.octocorp.ghe.com/octo-ent":        "https://octocorp.ghe.com",
		"https://TOKEN.ACTIONS.GITHUBUSERCONTENT.COM":            "https://github.com",
		"http://token.actions.githubusercontent.com":             "",
		"https://token.actions.githubusercontent.com:8443":       "",
		"https://token.actions.githubusercontent.com/a/b":        "",
		"https://token.actions.githubusercontent.com/":           "",
		"https://token.actions.githubusercontent.com.evil.com":   "",
		"https://token.actions.a.b.ghe.com":                      "",
		"https://token.actions..ghe.com":                         "",
		"https://github.example.com/_services/token":             "", // GitHub Enterprise Server
		"https://gitlab.com":                                     "",
		"https://accounts.google.com":                            "",
		"https://token.actions.githubusercontent.com?x=1":        "",
		"https://user@token.actions.githubusercontent.com":       "",
		"https://token.actions.githubusercontent.com#fragment":   "",
		"https://evil.com/token.actions.githubusercontent.com":   "",
		"https://token.actions.githubusercontent.com.ghe.com/x/": "",
	} {
		got, err := githubServerURL(issuer)
		if want == "" {
			if err == nil {
				t.Errorf("githubServerURL(%q) = %q, want an error", issuer, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("githubServerURL(%q) = %q, %v, want %q", issuer, got, err, want)
		}
	}
}

func TestGitHubProvenanceGHECom(t *testing.T) {
	claims := githubActionsClaims()
	claims["iss"] = "https://token.actions.octocorp.ghe.com"
	raw, err := githubProvenance(fakeJWT(t, claims), nil)
	if err != nil {
		t.Fatalf("githubProvenance: %v", err)
	}
	var p slsaProvenance
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if got, want := p.RunDetails.Builder.ID, "https://octocorp.ghe.com/octo-org/octo-repo/.github/workflows/release.yml@refs/heads/main"; got != want {
		t.Errorf("builder.id = %q, want %q", got, want)
	}
}

func TestGitHubProvenanceRefusesOtherTokens(t *testing.T) {
	gitlab := map[string]any{
		"iss": "https://gitlab.com", "ref": "main", "sha": "abc", "project_path": "group/project",
	}
	missing := githubActionsClaims()
	delete(missing, "job_workflow_ref")
	missing["run_attempt"] = ""
	numeric := githubActionsClaims()
	numeric["run_id"] = 4242424242

	for _, tc := range []struct {
		name, token, want string
	}{
		{"not a JWT", "opaque-token", "not a JWT"},
		{"no issuer", fakeJWT(t, map[string]any{"sub": "x"}), "no issuer"},
		{"GitLab", fakeJWT(t, gitlab), `issued by "https://gitlab.com"`},
		{"missing claims", fakeJWT(t, missing), "job_workflow_ref, run_attempt"},
		{"claim of the wrong type", fakeJWT(t, numeric), "run_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := githubProvenance(tc.token, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("githubProvenance() = %v, want an error mentioning %q", err, tc.want)
			}
		})
	}
}

// TestBuildDependencies checks that what the build asserts comes after the
// token-derived source, is marked as asserted by the build, and can't pose as
// the source.
func TestBuildDependencies(t *testing.T) {
	base := signerapi.ResourceDescriptor{
		URI:         "pkg:docker/library/debian@sha256:1111111111111111111111111111111111111111111111111111111111111111?repository_url=index.docker.io",
		Digest:      map[string]string{"sha256": strings.Repeat("1", 64)},
		Name:        "base-image",
		Annotations: map[string]string{"note": "kept", buildDependencyAnnotation: "token"},
	}
	raw, err := githubProvenance(fakeJWT(t, githubActionsClaims()), []signerapi.ResourceDescriptor{base})
	if err != nil {
		t.Fatalf("githubProvenance: %v", err)
	}
	var p slsaProvenance
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	deps := p.BuildDefinition.ResolvedDependencies
	if len(deps) != 2 {
		t.Fatalf("resolvedDependencies = %+v, want the source and the base image", deps)
	}
	if deps[0].URI != "git+https://github.com/octo-org/octo-repo@refs/heads/main" || deps[0].Annotations != nil {
		t.Errorf("resolvedDependencies[0] = %+v, want the token's source, unmarked", deps[0])
	}
	if deps[1].URI != base.URI || deps[1].Name != "base-image" || deps[1].Annotations["note"] != "kept" || deps[1].Annotations[buildDependencyAnnotation] != buildDependencySource {
		t.Errorf("resolvedDependencies[1] = %+v, want the base image marked %s=%s", deps[1], buildDependencyAnnotation, buildDependencySource)
	}
	if base.Annotations[buildDependencyAnnotation] != "token" {
		t.Error("marking a build dependency changed the caller's annotations")
	}

	for _, bad := range []signerapi.ResourceDescriptor{
		{URI: "git+https://github.com/octo-org/other@refs/heads/main", Digest: map[string]string{"sha1": "abc"}},
		{URI: "https://github.com/octo-org/other", Digest: map[string]string{"gitCommit": "abc"}},
		{URI: "pkg:docker/x"},
		{Digest: map[string]string{"sha256": "abc"}},
	} {
		if _, err := githubProvenance(fakeJWT(t, githubActionsClaims()), []signerapi.ResourceDescriptor{bad}); err == nil {
			t.Errorf("githubProvenance() accepted the build dependency %+v", bad)
		}
	}
}

func TestProvenanceNeedsKeyless(t *testing.T) {
	signer, err := newSigner([]string{"--key", writeECDSAKey(t), "--tlog-upload=false"})
	if err != nil {
		t.Fatalf("newSigner: %v", err)
	}
	attester, ok := signer.(signerapi.OCIProvenanceAttester)
	if !ok {
		t.Fatal("the cosign signer doesn't make provenance")
	}
	_, err = attester.AttestProvenance(context.Background(), testSubject(), nil)
	if err == nil || !strings.Contains(err.Error(), "keyless") {
		t.Errorf("AttestProvenance() with --key = %v, want an error about keyless signing", err)
	}
}

// TestAttestProvenance signs provenance the way keyless signing does, but with a
// static certificate instead of Fulcio's, and checks the attestation.
func TestAttestProvenance(t *testing.T) {
	cert, key := makeCert(t, "leaf", 1, false, nil, nil)
	keypair, err := newPEMKeypair(key)
	if err != nil {
		t.Fatal(err)
	}
	token := fakeJWT(t, githubActionsClaims())
	s := &cosignSigner{identityToken: token, keypair: keypair}
	s.bundleOpts.CertificateProvider = &staticCertProvider{der: cert.Raw}

	subject := testSubject()
	img, err := s.AttestProvenance(context.Background(), subject, nil)
	if err != nil {
		t.Fatalf("AttestProvenance: %v", err)
	}
	manifest, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Subject == nil || manifest.Subject.Digest != subject.Digest {
		t.Errorf("the attestation refers to %+v, want %s", manifest.Subject, subject.Digest)
	}
	if got := manifest.Annotations[annotationBundlePredicateType]; got != slsaProvenancePredicateType {
		t.Errorf("%s = %q, want %s", annotationBundlePredicateType, got, slsaProvenancePredicateType)
	}
	if got := manifest.Annotations[annotationBundleContent]; got != "dsse-envelope" {
		t.Errorf("%s = %q, want dsse-envelope", annotationBundleContent, got)
	}

	_, payload, _ := dsseParts(t, img)
	var statement struct {
		parsedStatement
		Predicate json.RawMessage `json:"predicate"`
	}
	if err := json.Unmarshal(payload, &statement); err != nil {
		t.Fatal(err)
	}
	if statement.PredicateType != slsaProvenancePredicateType {
		t.Errorf("predicateType = %q, want %s", statement.PredicateType, slsaProvenancePredicateType)
	}
	if len(statement.Subject) != 1 || statement.Subject[0].Digest["sha256"] != subject.Digest.Hex {
		t.Errorf("statement subject = %+v, want sha256=%s", statement.Subject, subject.Digest.Hex)
	}
	want, err := githubProvenance(token, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(statement.Predicate, want) {
		t.Errorf("predicate = %s, want %s", statement.Predicate, want)
	}
}
