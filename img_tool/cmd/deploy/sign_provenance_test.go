package deploy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/static"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/signer"
)

// fakeProvenance records the provenance requests it gets, and makes artifacts
// that refer to the request's subject (or to wrongSubject, if set).
type fakeProvenance struct {
	requests     []signer.ProvenanceRequest
	wrongSubject *registryv1.Descriptor
}

func (f *fakeProvenance) ProvenanceArtifacts(_ context.Context, request signer.ProvenanceRequest) ([]registryv1.Image, error) {
	f.requests = append(f.requests, request)
	refersTo := request.Subject
	if f.wrongSubject != nil {
		refersTo = *f.wrongSubject
	}
	img, err := mutate.AppendLayers(empty.Image, static.NewLayer([]byte("{}"), "application/vnd.dev.sigstore.bundle.v0.3+json"))
	if err != nil {
		return nil, err
	}
	return []registryv1.Image{mutate.Subject(img, refersTo).(registryv1.Image)}, nil
}

func digestOf(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func indexOp() api.IndexedPushDeployOperation {
	op := api.IndexedPushDeployOperation{}
	op.RootKind = "index"
	op.Root = api.Descriptor{MediaType: "application/vnd.oci.image.index.v1+json", Digest: digestOf("1"), Size: 10}
	op.Manifests = []api.ManifestDeployInfo{
		{Descriptor: api.Descriptor{MediaType: "application/vnd.oci.image.manifest.v1+json", Digest: digestOf("2"), Size: 20}},
		{Descriptor: api.Descriptor{MediaType: "application/vnd.oci.image.manifest.v1+json", Digest: digestOf("3"), Size: 30}},
	}
	op.OriginalBaseImageRegistries = []string{"index.docker.io"}
	op.OriginalBaseImageRepository = "library/debian"
	op.OriginalBaseImageDigest = digestOf("a")
	return op
}

func TestAttestProvenance(t *testing.T) {
	op := indexOp()
	var emitted []string
	emit := func(_ context.Context, _ api.IndexedPushDeployOperation, s api.Descriptor, imgs []registryv1.Image) error {
		emitted = append(emitted, s.Digest)
		return nil
	}

	// The provenance target makes provenance for each signed subject.
	targets := normalizeTargets([]string{api.SignTargetChildManifests, api.SignTargetProvenance})
	plugin := &fakeProvenance{}
	for _, subject := range collectSubjects(op, targets) {
		if err := attestProvenance(context.Background(), op, subject, plugin, emit); err != nil {
			t.Fatalf("attestProvenance(%s) = %v", subject.Digest, err)
		}
	}
	if len(plugin.requests) != 3 || strings.Join(emitted, ",") != strings.Join([]string{digestOf("1"), digestOf("2"), digestOf("3")}, ",") {
		t.Fatalf("made provenance for %v, want the index and both manifests", emitted)
	}
	root := plugin.requests[0]
	if root.Subject.Digest.String() != digestOf("1") || root.Subject.MediaType != "application/vnd.oci.image.index.v1+json" || root.Subject.Size != 10 {
		t.Errorf("subject = %+v, want the root's descriptor", root.Subject)
	}
	// The base image the build recorded is the root's build dependency.
	if len(root.BuildDependencies) != 1 || root.BuildDependencies[0].URI != "pkg:docker/library/debian@"+digestOf("a")+"?repository_url=index.docker.io" {
		t.Errorf("build dependencies of the root = %+v, want the base image", root.BuildDependencies)
	}
	if deps := plugin.requests[1].BuildDependencies; len(deps) != 0 {
		t.Errorf("build dependencies of a child = %+v, want none", deps)
	}

	// Without a recorded base image, there are no build dependencies.
	op.OriginalBaseImageDigest = ""
	plugin = &fakeProvenance{}
	if err := attestProvenance(context.Background(), op, op.Root, plugin, emit); err != nil {
		t.Fatal(err)
	}
	if deps := plugin.requests[0].BuildDependencies; len(deps) != 0 {
		t.Errorf("build dependencies = %+v, want none", deps)
	}

	// The provenance must refer to the subject.
	other := registryv1.Descriptor{Digest: registryv1.Hash{Algorithm: "sha256", Hex: strings.Repeat("9", 64)}}
	err := attestProvenance(context.Background(), op, op.Root, &fakeProvenance{wrongSubject: &other}, emit)
	if err == nil || !strings.Contains(err.Error(), "doesn't refer to") {
		t.Errorf("attestProvenance() = %v, want an error about the subject", err)
	}
}

// TestProvenanceTarget checks that provenance is not part of "all", and that
// it alone doesn't sign a referrer.
func TestProvenanceTarget(t *testing.T) {
	if normalizeTargets([]string{"all"})[api.SignTargetProvenance] {
		t.Error(`"all" selects provenance`)
	}
	setting := filepath.Join(t.TempDir(), "setting.json")
	if err := os.WriteFile(setting, []byte(`{"schema_version":1,"mode":"command","tool":"true"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := signer.Discover(nil, nil, setting)
	if err != nil {
		t.Fatal(err)
	}
	referrer := api.IndexedPushDeployOperation{}
	referrer.Referrer = true
	referrer.Root = api.Descriptor{Digest: digestOf("4")}
	if decideSigning(referrer, store, false, normalizeTargets([]string{api.SignTargetProvenance})).sign {
		t.Error("the provenance target signs a referrer")
	}
	referrer.Sign = &api.SignConfig{Targets: []string{api.SignTargetProvenance}}
	if decideSigning(referrer, store, false, nil).sign {
		t.Error("a referrer op with only the provenance target is signed")
	}
}
