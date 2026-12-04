package signer

import (
	"strings"
	"testing"
)

func TestBaseImageDependency(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	dep, ok, err := BaseImageDependency([]string{"index.docker.io", "mirror.gcr.io"}, "library/debian", digest)
	if err != nil || !ok {
		t.Fatalf("BaseImageDependency() = %v, %v", ok, err)
	}
	if want := "pkg:docker/library/debian@" + digest + "?repository_url=index.docker.io"; dep.URI != want {
		t.Errorf("uri = %q, want %q", dep.URI, want)
	}
	if dep.Digest["sha256"] != strings.Repeat("a", 64) || dep.Name != "base-image" {
		t.Errorf("dependency = %+v", dep)
	}

	if _, ok, err := BaseImageDependency(nil, "library/debian", ""); ok || err != nil {
		t.Errorf("BaseImageDependency() without a digest = %v, %v, want none", ok, err)
	}
	if _, _, err := BaseImageDependency(nil, "library/debian", "latest"); err == nil {
		t.Error("BaseImageDependency() accepted an invalid digest")
	}
}
