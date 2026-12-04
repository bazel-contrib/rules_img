package plugin

import (
	"bytes"
	"context"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/bazel-contrib/rules_img_signer_cosign/pkg/signerapi"
)

type fakeProvenanceAttester struct {
	subject v1.Descriptor
	deps    []signerapi.ResourceDescriptor
}

func (f *fakeProvenanceAttester) AttestProvenance(_ context.Context, subject v1.Descriptor, deps []signerapi.ResourceDescriptor) (v1.Image, error) {
	f.subject, f.deps = subject, deps
	return BuildArtifact("application/vnd.test", []ArtifactLayer{{MediaType: "application/json", Data: []byte("{}")}}, &subject, nil)
}

func TestRunProvenance(t *testing.T) {
	const request = `{
		"subject": {"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": "sha256:2222222222222222222222222222222222222222222222222222222222222222", "size": 7},
		"build_dependencies": [{"uri": "pkg:docker/library/debian@sha256:1111111111111111111111111111111111111111111111111111111111111111", "digest": {"sha256": "1111111111111111111111111111111111111111111111111111111111111111"}, "name": "base-image"}]
	}`
	attester := &fakeProvenanceAttester{}
	var out bytes.Buffer
	if err := RunProvenance(context.Background(), attester, strings.NewReader(request), &out); err != nil {
		t.Fatalf("RunProvenance: %v", err)
	}
	if attester.subject.Digest.Hex != strings.Repeat("2", 64) || attester.subject.Size != 7 {
		t.Errorf("subject = %+v", attester.subject)
	}
	if len(attester.deps) != 1 || attester.deps[0].Name != "base-image" || attester.deps[0].Digest["sha256"] != strings.Repeat("1", 64) {
		t.Errorf("build dependencies = %+v", attester.deps)
	}
	if !bytes.Contains(out.Bytes(), []byte("index.json")) {
		t.Error("RunProvenance wrote no OCI layout")
	}

	// No build dependencies is fine; no subject isn't.
	if err := RunProvenance(context.Background(), attester, strings.NewReader(`{"subject": {"mediaType": "x", "digest": "sha256:2222222222222222222222222222222222222222222222222222222222222222", "size": 1}}`), &bytes.Buffer{}); err != nil {
		t.Errorf("RunProvenance without build dependencies: %v", err)
	}
	if err := RunProvenance(context.Background(), attester, strings.NewReader(`{}`), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "no subject") {
		t.Errorf("RunProvenance without a subject = %v, want an error", err)
	}
}

func TestDispatchProvenanceNeedsCapability(t *testing.T) {
	newSigner := func([]string) (signerapi.OCIArtifactSigner, error) { return signOnly{}, nil }
	err := Dispatch(context.Background(), []string{ProvenanceSubcommand}, newSigner)
	if err == nil || !strings.Contains(err.Error(), "can't make SLSA provenance") {
		t.Errorf("Dispatch(%s) of a plugin without provenance = %v", ProvenanceSubcommand, err)
	}
}

type signOnly struct{}

func (signOnly) Sign(context.Context, v1.Descriptor) (v1.Image, error) { return nil, nil }
