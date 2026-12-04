// Package plugin provides the shared entrypoint and OCI-layout helpers for the
// rules_img notation signer plugin. It is a self-contained copy (no dependency
// on rules_img) so this module can be released independently.
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/bazel-contrib/rules_img_signer_cosign/pkg/signerapi"
)

// Subcommand is the verb `img deploy` invokes signer plugins with to sign.
const Subcommand = "sign-oci-artifact"

// AttestSubcommand is the verb `img deploy` invokes signer plugins with to make
// an attestation (of an SBOM, say) about an image.
const AttestSubcommand = "attest-oci-artifact"

// ProvenanceSubcommand is the verb `img deploy` invokes signer plugins with to
// generate and sign SLSA build provenance about an image.
const ProvenanceSubcommand = "provenance-oci-artifact"

// AttestRequest is what the attest-oci-artifact subcommand reads from stdin.
type AttestRequest struct {
	// Subject is the descriptor of the manifest the attestation is about.
	Subject v1.Descriptor `json:"subject"`
	// PredicateType is the type of Predicate, such as
	// https://cyclonedx.org/bom.
	PredicateType string `json:"predicate_type"`
	// Predicate is recorded in the in-toto statement as it is.
	Predicate json.RawMessage `json:"predicate"`
}

// ProvenanceRequest is what the provenance-oci-artifact subcommand reads from
// stdin. Unlike AttestRequest, it carries no predicate: the plugin generates
// the provenance from its signing identity, so what it says about the build
// platform can't come from the caller.
type ProvenanceRequest struct {
	// Subject is the descriptor of the manifest the provenance is about.
	Subject v1.Descriptor `json:"subject"`
	// BuildDependencies are resolved dependencies that only the build knows
	// about, such as the base image. The plugin records them after the ones
	// it derives itself, marked as asserted by the build.
	BuildDependencies []signerapi.ResourceDescriptor `json:"build_dependencies,omitempty"`
}

// Run reads the subject descriptor from stdin, signs it, and writes the OCI
// image layout tar of the signature artifact to stdout.
func Run(ctx context.Context, signer signerapi.OCIArtifactSigner, stdin io.Reader, stdout io.Writer) error {
	var subject v1.Descriptor
	if err := json.NewDecoder(stdin).Decode(&subject); err != nil {
		return fmt.Errorf("decoding subject descriptor from stdin: %w", err)
	}
	if subject.Digest.Hex == "" {
		return fmt.Errorf("subject descriptor has no digest")
	}
	img, err := signer.Sign(ctx, subject)
	if err != nil {
		return fmt.Errorf("signing subject %s: %w", subject.Digest, err)
	}
	if img == nil {
		return fmt.Errorf("signer returned no artifact")
	}
	if err := WriteArtifact(stdout, []v1.Image{img}); err != nil {
		return fmt.Errorf("writing signature OCI layout: %w", err)
	}
	return nil
}

// RunAttest reads an AttestRequest from stdin, attests its predicate about its
// subject, and writes the OCI image layout tar of the attestation artifact to
// stdout.
func RunAttest(ctx context.Context, attester signerapi.OCIArtifactAttester, stdin io.Reader, stdout io.Writer) error {
	var request AttestRequest
	if err := json.NewDecoder(stdin).Decode(&request); err != nil {
		return fmt.Errorf("decoding the attestation request from stdin: %w", err)
	}
	switch {
	case request.Subject.Digest.Hex == "":
		return fmt.Errorf("the attestation request has no subject digest")
	case request.PredicateType == "":
		return fmt.Errorf("the attestation request has no predicate type")
	case len(request.Predicate) == 0:
		return fmt.Errorf("the attestation request has no predicate")
	}
	img, err := attester.Attest(ctx, request.Subject, request.PredicateType, request.Predicate)
	if err != nil {
		return fmt.Errorf("attesting %s about %s: %w", request.PredicateType, request.Subject.Digest, err)
	}
	if img == nil {
		return fmt.Errorf("attester returned no artifact")
	}
	if err := WriteArtifact(stdout, []v1.Image{img}); err != nil {
		return fmt.Errorf("writing attestation OCI layout: %w", err)
	}
	return nil
}

// RunProvenance reads a ProvenanceRequest from stdin, generates and signs SLSA
// provenance about its subject, and writes the OCI image layout tar of the
// attestation artifact to stdout.
func RunProvenance(ctx context.Context, attester signerapi.OCIProvenanceAttester, stdin io.Reader, stdout io.Writer) error {
	var request ProvenanceRequest
	if err := json.NewDecoder(stdin).Decode(&request); err != nil {
		return fmt.Errorf("decoding the provenance request from stdin: %w", err)
	}
	if request.Subject.Digest.Hex == "" {
		return fmt.Errorf("the provenance request has no subject digest")
	}
	img, err := attester.AttestProvenance(ctx, request.Subject, request.BuildDependencies)
	if err != nil {
		return fmt.Errorf("attesting the provenance of %s: %w", request.Subject.Digest, err)
	}
	if img == nil {
		return fmt.Errorf("attester returned no artifact")
	}
	if err := WriteArtifact(stdout, []v1.Image{img}); err != nil {
		return fmt.Errorf("writing provenance OCI layout: %w", err)
	}
	return nil
}

// Dispatch is a convenience for plugin main functions: it requires the
// sign-oci-artifact (or attest-oci-artifact, or provenance-oci-artifact)
// subcommand, builds a signer from the remaining args, and runs the protocol
// over stdin/stdout.
func Dispatch(ctx context.Context, args []string, newSigner func(args []string) (signerapi.OCIArtifactSigner, error)) error {
	if len(args) == 0 || args[0] != Subcommand && args[0] != AttestSubcommand && args[0] != ProvenanceSubcommand {
		return fmt.Errorf("expected %q, %q or %q subcommand", Subcommand, AttestSubcommand, ProvenanceSubcommand)
	}
	signer, err := newSigner(args[1:])
	if err != nil {
		return err
	}
	switch args[0] {
	case AttestSubcommand:
		attester, ok := signer.(signerapi.OCIArtifactAttester)
		if !ok {
			return fmt.Errorf("this plugin can't make attestations (%s)", AttestSubcommand)
		}
		return RunAttest(ctx, attester, os.Stdin, os.Stdout)
	case ProvenanceSubcommand:
		attester, ok := signer.(signerapi.OCIProvenanceAttester)
		if !ok {
			return fmt.Errorf("this plugin can't make SLSA provenance (%s)", ProvenanceSubcommand)
		}
		return RunProvenance(ctx, attester, os.Stdin, os.Stdout)
	}
	return Run(ctx, signer, os.Stdin, os.Stdout)
}
