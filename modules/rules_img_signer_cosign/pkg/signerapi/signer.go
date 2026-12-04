// Package signerapi holds a local, dependency-free copy of the OCIArtifactSigner
// interface. It is intentionally decoupled from rules_img so this plugin module
// can be built and released independently.
package signerapi

import (
	"context"
	"encoding/json"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// OCIArtifactSigner abstracts the creation of OCI-native signature artifacts.
//
// Sign generates a signature for the given target artifact. The subject
// descriptor carries the digest, size, and mediaType of the target. It returns
// a v1.Image representing the OCI signature artifact, linked via the OCI 1.1
// subject field, ready to be pushed to a registry as a referrer.
type OCIArtifactSigner interface {
	Sign(ctx context.Context, subject v1.Descriptor) (v1.Image, error)
}

// OCIArtifactAttester is implemented by signers that can also make in-toto
// attestations (the attest-oci-artifact subcommand).
//
// Attest attests predicate, of predicateType, about subject. It returns a
// v1.Image representing the attestation artifact, linked to subject via the OCI
// 1.1 subject field, ready to be pushed to a registry as a referrer.
type OCIArtifactAttester interface {
	Attest(ctx context.Context, subject v1.Descriptor, predicateType string, predicate json.RawMessage) (v1.Image, error)
}

// ResourceDescriptor is an in-toto ResourceDescriptor, as SLSA provenance
// records its resolved dependencies.
type ResourceDescriptor struct {
	URI         string            `json:"uri,omitempty"`
	Digest      map[string]string `json:"digest,omitempty"`
	Name        string            `json:"name,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// OCIProvenanceAttester is implemented by signers that can generate SLSA build
// provenance themselves (the provenance-oci-artifact subcommand).
//
// AttestProvenance attests SLSA provenance about subject. The signer derives
// what the provenance says about the build platform from its own signing
// identity (such as the claims of the OIDC token it signs with), never from the
// caller. buildDependencies are what only the build knows (such as the base
// image); the signer records them as asserted by the build. It returns the
// attestation artifact, linked to subject via the OCI 1.1 subject field.
type OCIProvenanceAttester interface {
	AttestProvenance(ctx context.Context, subject v1.Descriptor, buildDependencies []ResourceDescriptor) (v1.Image, error)
}
