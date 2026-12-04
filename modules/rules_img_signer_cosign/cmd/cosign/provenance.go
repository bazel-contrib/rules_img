package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/bazel-contrib/rules_img_signer_cosign/pkg/signerapi"
)

const (
	// slsaProvenancePredicateType is the predicate type of SLSA build
	// provenance v1.
	slsaProvenancePredicateType = "https://slsa.dev/provenance/v1"
	// githubWorkflowBuildType is the SLSA build type of a GitHub Actions
	// workflow run, as actions/attest-build-provenance records it.
	githubWorkflowBuildType = "https://actions.github.io/buildtypes/workflow/v1"

	// buildDependencyAnnotation marks the resolved dependencies that the build
	// (img deploy) asserted, as opposed to the ones derived from the identity
	// token. Its value is buildDependencySource.
	buildDependencyAnnotation = "com.github.bazel-contrib.rules-img.provenance.source"
	buildDependencySource     = "build"
)

// githubClaims are the claims of a GitHub Actions OIDC token that SLSA
// provenance is generated from: the claims actions/attest-build-provenance
// requires.
type githubClaims struct {
	Issuer            string `json:"iss"`
	Ref               string `json:"ref"`
	SHA               string `json:"sha"`
	Repository        string `json:"repository"`
	EventName         string `json:"event_name"`
	JobWorkflowRef    string `json:"job_workflow_ref"`
	WorkflowRef       string `json:"workflow_ref"`
	RepositoryID      string `json:"repository_id"`
	RepositoryOwnerID string `json:"repository_owner_id"`
	RunnerEnvironment string `json:"runner_environment"`
	RunID             string `json:"run_id"`
	RunAttempt        string `json:"run_attempt"`
}

// requiredGitHubClaims lists the claims of githubClaims, in the order
// actions/attest-build-provenance checks them.
var requiredGitHubClaims = []string{
	"iss", "ref", "sha", "repository", "event_name", "job_workflow_ref",
	"workflow_ref", "repository_id", "repository_owner_id", "runner_environment",
	"run_id", "run_attempt",
}

// slsaProvenance is a SLSA v1 provenance predicate of the GitHub Actions
// workflow build type. Its field order is that of
// actions/attest-build-provenance.
type slsaProvenance struct {
	BuildDefinition struct {
		BuildType          string `json:"buildType"`
		ExternalParameters struct {
			Workflow struct {
				Ref        string `json:"ref"`
				Repository string `json:"repository"`
				Path       string `json:"path"`
			} `json:"workflow"`
		} `json:"externalParameters"`
		InternalParameters struct {
			GitHub struct {
				EventName         string `json:"event_name"`
				RepositoryID      string `json:"repository_id"`
				RepositoryOwnerID string `json:"repository_owner_id"`
				RunnerEnvironment string `json:"runner_environment"`
			} `json:"github"`
		} `json:"internalParameters"`
		ResolvedDependencies []signerapi.ResourceDescriptor `json:"resolvedDependencies"`
	} `json:"buildDefinition"`
	RunDetails struct {
		Builder struct {
			ID string `json:"id"`
		} `json:"builder"`
		Metadata struct {
			InvocationID string `json:"invocationId"`
		} `json:"metadata"`
	} `json:"runDetails"`
}

// AttestProvenance attests SLSA build provenance about subject. The provenance
// is generated from the claims of the identity token that Fulcio certifies the
// signing key with, so it agrees with the certificate's extensions by
// construction, and nothing in the environment can change what it says. Only
// keyless signing with a GitHub Actions token is supported.
func (s *cosignSigner) AttestProvenance(ctx context.Context, subject v1.Descriptor, buildDependencies []signerapi.ResourceDescriptor) (v1.Image, error) {
	if s.identityToken == "" {
		return nil, errors.New("SLSA provenance needs keyless signing on GitHub Actions: it is generated from the claims of the OIDC identity token that Fulcio certifies, and signing with --key has no token. Sign keyless, or remove \"provenance\" from the targets of the signing_config")
	}
	predicate, err := githubProvenance(s.identityToken, buildDependencies)
	if err != nil {
		return nil, err
	}
	return s.attestation(ctx, subject, slsaProvenancePredicateType, predicate)
}

// githubProvenance generates the SLSA provenance predicate of a GitHub Actions
// workflow run from the claims of its OIDC token, exactly as
// actions/attest-build-provenance does, followed by the build's dependencies.
//
// The server URL is derived from the token's issuer, not from
// $GITHUB_SERVER_URL as actions/attest-build-provenance does. For the issuers
// both accept, the two agree.
func githubProvenance(token string, buildDependencies []signerapi.ResourceDescriptor) (json.RawMessage, error) {
	claims, err := parseGitHubClaims(token)
	if err != nil {
		return nil, err
	}
	serverURL, err := githubServerURL(claims.Issuer)
	if err != nil {
		return nil, err
	}
	extra, err := markBuildDependencies(buildDependencies)
	if err != nil {
		return nil, err
	}

	// owner/repo/.github/workflows/main.yml@refs/heads/main -> .github/workflows/main.yml
	workflowPath, _, _ := strings.Cut(strings.Replace(claims.WorkflowRef, claims.Repository+"/", "", 1), "@")

	var p slsaProvenance
	p.BuildDefinition.BuildType = githubWorkflowBuildType
	p.BuildDefinition.ExternalParameters.Workflow.Ref = claims.Ref
	p.BuildDefinition.ExternalParameters.Workflow.Repository = serverURL + "/" + claims.Repository
	p.BuildDefinition.ExternalParameters.Workflow.Path = workflowPath
	p.BuildDefinition.InternalParameters.GitHub.EventName = claims.EventName
	p.BuildDefinition.InternalParameters.GitHub.RepositoryID = claims.RepositoryID
	p.BuildDefinition.InternalParameters.GitHub.RepositoryOwnerID = claims.RepositoryOwnerID
	p.BuildDefinition.InternalParameters.GitHub.RunnerEnvironment = claims.RunnerEnvironment
	p.BuildDefinition.ResolvedDependencies = append([]signerapi.ResourceDescriptor{{
		URI:    "git+" + serverURL + "/" + claims.Repository + "@" + claims.Ref,
		Digest: map[string]string{"gitCommit": claims.SHA},
	}}, extra...)
	p.RunDetails.Builder.ID = serverURL + "/" + claims.JobWorkflowRef
	p.RunDetails.Metadata.InvocationID = serverURL + "/" + claims.Repository + "/actions/runs/" + claims.RunID + "/attempts/" + claims.RunAttempt
	return json.Marshal(p)
}

// parseGitHubClaims reads the claims of a JWT without verifying it: Fulcio
// verifies the very same token before it certifies the key that signs the
// provenance, so a forged token yields no attestation.
func parseGitHubClaims(token string) (githubClaims, error) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return githubClaims{}, errors.New("SLSA provenance is generated from the claims of the OIDC identity token, but the token is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return githubClaims{}, fmt.Errorf("decoding the claims of the OIDC identity token: %w", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(payload, &raw); err != nil {
		return githubClaims{}, fmt.Errorf("parsing the claims of the OIDC identity token: %w", err)
	}

	// The issuer comes first, so a token from another platform gets an error
	// about the platform rather than about its claims.
	var issuer string
	if err := json.Unmarshal(raw["iss"], &issuer); err != nil || issuer == "" {
		return githubClaims{}, errors.New("the OIDC identity token has no issuer (iss)")
	}
	if _, err := githubServerURL(issuer); err != nil {
		return githubClaims{}, err
	}

	var missing []string
	for _, name := range requiredGitHubClaims {
		var value string
		if err := json.Unmarshal(raw[name], &value); err != nil || value == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return githubClaims{}, fmt.Errorf("the GitHub Actions identity token lacks the claims SLSA provenance is generated from: %s (got the token of a GitHub Actions job?)", strings.Join(missing, ", "))
	}
	var claims githubClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return githubClaims{}, fmt.Errorf("parsing the claims of the OIDC identity token: %w", err)
	}
	return claims, nil
}

// githubServerURL returns the URL of the GitHub instance whose Actions OIDC
// provider is issuer: https://github.com for token.actions.githubusercontent.com,
// https://<name>.ghe.com for token.actions.<name>.ghe.com (GitHub Enterprise
// Cloud with data residency). Both may carry an enterprise slug as their path.
// These are the issuers actions/attest-build-provenance accepts.
func githubServerURL(issuer string) (string, error) {
	unsupported := fmt.Errorf("SLSA provenance supports GitHub Actions OIDC tokens only (issued by https://token.actions.githubusercontent.com or https://token.actions.<name>.ghe.com), but the identity token was issued by %q. Remove \"provenance\" from the targets of the signing_config, or sign on GitHub Actions", issuer)
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", unsupported
	}
	if slug := strings.TrimPrefix(u.Path, "/"); u.Path != "" && (slug == "" || strings.Contains(slug, "/")) {
		return "", unsupported
	}
	host := strings.ToLower(u.Hostname())
	if host == "token.actions.githubusercontent.com" {
		return "https://github.com", nil
	}
	if name, ok := strings.CutPrefix(host, "token.actions."); ok {
		if name, ok := strings.CutSuffix(name, ".ghe.com"); ok && name != "" && !strings.Contains(name, ".") {
			return "https://" + name + ".ghe.com", nil
		}
	}
	return "", unsupported
}

// markBuildDependencies validates the dependencies the build asserts and marks
// each as asserted by the build. They must not look like the source dependency,
// which only the identity token names.
func markBuildDependencies(deps []signerapi.ResourceDescriptor) ([]signerapi.ResourceDescriptor, error) {
	var out []signerapi.ResourceDescriptor
	for _, d := range deps {
		if d.URI == "" || len(d.Digest) == 0 {
			return nil, fmt.Errorf("the build dependency %+v needs a uri and a digest", d)
		}
		if strings.HasPrefix(d.URI, "git+") {
			return nil, fmt.Errorf("the build dependency %s is a git source: the provenance takes its source from the identity token only", d.URI)
		}
		for algorithm := range d.Digest {
			if strings.HasPrefix(algorithm, "git") {
				return nil, fmt.Errorf("the build dependency %s has a %s digest: the provenance takes its source from the identity token only", d.URI, algorithm)
			}
		}
		annotations := make(map[string]string, len(d.Annotations)+1)
		for k, v := range d.Annotations {
			annotations[k] = v
		}
		annotations[buildDependencyAnnotation] = buildDependencySource
		d.Annotations = annotations
		out = append(out, d)
	}
	return out, nil
}
