package registryopts

import (
	"strings"
	"testing"
)

func TestExplicitRegistryReferences(t *testing.T) {
	setInsecureForTest(t, false)
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct{ host, path, wantHost, wantPath string }{
		{"registry", "team/demo", "registry", "team/demo"},
		{"reg.example.com/project/images", "team/demo", "reg.example.com", "project/images/team/demo"},
		{"localhost:5000/project/", "demo", "localhost:5000", "project/demo"},
		{"Registry", "app", "Registry", "app"},
		{"registry:5000", "app", "registry:5000", "app"},
		{"localhost", "app", "localhost", "app"},
		{"example.org", "team.example/app", "example.org", "team.example/app"},
		{"docker.io", "app", "index.docker.io", "library/app"},
		{"index.docker.io", "team/app", "index.docker.io", "team/app"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			repo, err := NewRepository(tc.host, tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if repo.RegistryStr() != tc.wantHost || repo.RepositoryStr() != tc.wantPath {
				t.Fatalf("got %v, want host %q, path %q", repo, tc.wantHost, tc.wantPath)
			}
			tag, err := NewTag(tc.host, tc.path, "v1.0")
			if err != nil || tag.Context() != repo || tag.TagStr() != "v1.0" {
				t.Errorf("tag = %v, %v", tag, err)
			}
			ref, err := NewDigest(tc.host, tc.path, digest)
			if err != nil || ref.Context() != repo || ref.DigestStr() != digest {
				t.Errorf("digest = %v, %v", ref, err)
			}
		})
	}
	SetInsecure(true)
	ref, err := NewTag("registry", "app", "v1")
	if err != nil || ref.Scheme() != "http" {
		t.Errorf("insecure tag = %v, %v", ref, err)
	}
}

func TestInvalidReferenceFields(t *testing.T) {
	for _, host := range []string{"", "registry/foo/../bar", "https://registry", "bad host"} {
		if _, err := NewRepository(host, "app"); err == nil {
			t.Errorf("accepted host %q", host)
		}
	}
	for _, path := range []string{"", "UPPER", "app:tag", "app@sha256:abcd", "team//app", "team/../app", "../app", "team/./app", "/app", "app/"} {
		if _, err := NewRepository("registry", path); err == nil {
			t.Errorf("accepted repository %q", path)
		}
	}
	for _, tag := range []string{"", "x/y", "bad:tag", "app@tag", strings.Repeat("a", 129)} {
		if _, err := NewTag("registry", "app", tag); err == nil {
			t.Errorf("accepted tag %q", tag)
		}
	}
	for _, digest := range []string{"", "sha256:abcd", "unknown:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("x", 64)} {
		if _, err := NewDigest("registry", "app", digest); err == nil {
			t.Errorf("accepted digest %q", digest)
		}
	}
}
