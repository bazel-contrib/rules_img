package manifest_variant_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/bazelbuild/rules_go/go/runfiles"
)

type descriptor struct {
	Digest      string
	Annotations map[string]string
	Platform    struct{ Variant string }
}

func readJSON(t *testing.T, name string, dst any) {
	t.Helper()
	path, err := runfiles.Rlocation(os.Getenv(name))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
}

func TestDefaultAMD64SelectsRebasedV1(t *testing.T) {
	var downstream descriptor
	readJSON(t, "DEFAULT_AMD64", &downstream)
	if got := downstream.Platform.Variant; got != "v1" {
		t.Errorf("rebased amd64 variant = %q, want v1", got)
	}
}

func TestBaseSelection(t *testing.T) {
	var downstream, actual descriptor
	readJSON(t, "DOWNSTREAM", &downstream)
	readJSON(t, "ACTUAL", &actual)
	if got := downstream.Annotations["org.opencontainers.image.base.digest"]; got != actual.Digest {
		t.Errorf("v8 target selected base %q, want the actual v8 child %q", got, actual.Digest)
	}
}

func TestManifestTagMatchesDescriptor(t *testing.T) {
	var index struct{ Manifests []descriptor }
	readJSON(t, "INDEX", &index)
	if len(index.Manifests) != 2 {
		t.Fatalf("expected the image and its SOCI index, got %d descriptors", len(index.Manifests))
	}
	for _, d := range index.Manifests {
		if got := d.Platform.Variant; got != "v9" {
			t.Errorf("descriptor %s variant = %q, want v9", d.Digest, got)
		}
	}
	rebased := index.Manifests[0]
	var deploy struct {
		Operations []struct {
			Command string
			Root    descriptor
			Tags    []string
		}
	}
	readJSON(t, "DEPLOY", &deploy)
	for _, op := range deploy.Operations {
		if op.Command == "registry_tag" && op.Root.Digest == rebased.Digest {
			want := "demo-arm64-" + rebased.Platform.Variant
			if !slices.Equal(op.Tags, []string{want}) {
				t.Errorf("tags for %s = %v, want [%s]", rebased.Digest, op.Tags, want)
			}
			return
		}
	}
	t.Fatalf("missing tag operation for %s", rebased.Digest)
}
