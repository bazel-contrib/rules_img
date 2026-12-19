package pull

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	registryv1 "github.com/google/go-containerregistry/pkg/v1"
)

func TestFilterManifests(t *testing.T) {
	descriptor := func(os, arch, variant string) registryv1.Descriptor {
		if os == "" {
			return registryv1.Descriptor{}
		}
		return registryv1.Descriptor{
			Platform: &registryv1.Platform{OS: os, Architecture: arch, Variant: variant},
		}
	}

	amd64 := descriptor("linux", "amd64", "")
	amd64v3 := descriptor("linux", "amd64", "v3")
	arm64v8 := descriptor("linux", "arm64", "v8")
	arm64 := descriptor("linux", "arm64", "")
	i386 := descriptor("linux", "386", "")
	windows := descriptor("windows", "amd64", "")
	attestation := descriptor("unknown", "unknown", "")
	noPlatform := descriptor("", "", "")

	all := []registryv1.Descriptor{amd64, amd64v3, arm64v8, arm64, i386, windows, attestation, noPlatform}

	for _, tc := range []struct {
		name  string
		specs []string
		want  []registryv1.Descriptor
	}{
		{
			name:  "no filter keeps everything",
			specs: nil,
			want:  all,
		},
		{
			// The variant-less arm64 entry and the v8 one normalize to the same platform.
			name:  "arm64 matches the v8 variant",
			specs: []string{"linux/arm64"},
			want:  []registryv1.Descriptor{arm64v8, arm64},
		},
		{
			name:  "explicit variant is respected",
			specs: []string{"linux/amd64/v3"},
			want:  []registryv1.Descriptor{amd64v3},
		},
		{
			// A spec that names no variant covers the whole architecture, so the filter
			// cannot take away a child the build would otherwise have selected.
			name:  "amd64 covers every amd64 variant",
			specs: []string{"linux/amd64"},
			want:  []registryv1.Descriptor{amd64, amd64v3},
		},
		{
			// containerd's Only() would also match linux/386 here.
			name:  "amd64 does not match other architectures",
			specs: []string{"linux/amd64", "windows/amd64"},
			want:  []registryv1.Descriptor{amd64, amd64v3, windows},
		},
		{
			name:  "attestations are dropped unless requested",
			specs: []string{"unknown/unknown"},
			want:  []registryv1.Descriptor{attestation},
		},
		{
			name:  "nothing matches",
			specs: []string{"linux/riscv64"},
			want:  []registryv1.Descriptor{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			matchers, err := parsePlatforms(tc.specs)
			if err != nil {
				t.Fatalf("parsePlatforms(%v) = %v", tc.specs, err)
			}
			got := filterManifests(all, matchers)
			if len(got) != len(tc.want) {
				t.Fatalf("filterManifests() kept %d descriptors, want %d: %v", len(got), len(tc.want), got)
			}
			for i := range got {
				if platformString(got[i]) != platformString(tc.want[i]) {
					t.Errorf("descriptor %d: got %s, want %s", i, platformString(got[i]), platformString(tc.want[i]))
				}
			}
		})
	}
}

func platformString(desc registryv1.Descriptor) string {
	if desc.Platform == nil {
		return "<no platform>"
	}
	return desc.Platform.String()
}

func TestParsePlatformsRejectsInvalidSpec(t *testing.T) {
	if _, err := parsePlatforms([]string{"linux/amd64/v3/extra"}); err == nil {
		t.Error("parsePlatforms() accepted a spec with too many components")
	}
}

// Record the actual request, not the reference string: registry/team/app can
// also mean the repository registry/team/app on Docker Hub.
type manifestTransport struct{ request string }

func (m *manifestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	if r.URL.Path != "/v2/" {
		m.request = r.Method + " " + r.URL.Host + r.URL.Path
		// Stop at the registry boundary, before the blob store is needed.
		w.WriteHeader(http.StatusNotFound)
	}
	resp := w.Result()
	resp.Request = r
	return resp, nil
}

func TestDownloadManifestSingleLabelRegistry(t *testing.T) {
	// Keep both possible destinations off the host's credential helpers.
	for _, key := range []string{
		"IMG_CREDENTIAL_HELPER", "IMG_CREDENTIAL_HELPER_OCI_REGISTRY", "IMG_USE_HOST_DOCKER_CONFIG",
		"IMG_REGISTRY_AUTH_HOST", "IMG_REGISTRY_AUTH_USERNAME", "IMG_REGISTRY_AUTH_PASSWORD", "IMG_REGISTRY_AUTH_BEARER_TOKEN",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("IMG_DOCKER_CONFIG_INLINE", `{"auths":{"registry":{"username":"test"},"https://index.docker.io/v1/":{"username":"test"}}}`)
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct{ tag, digest string }{{"v1", ""}, {"", digest}} {
		rt := &manifestTransport{}
		_, err := downloadManifest("registry", "team/app", tc.tag, tc.digest, nil, rt)
		if want := "GET registry/v2/team/app/manifests/" + tc.tag + tc.digest; rt.request != want || err == nil {
			t.Fatalf("got %q, want %q followed by 404 (err: %v)", rt.request, want, err)
		}
	}
}

func TestSourceRepositorySingleLabelRegistry(t *testing.T) {
	repo, err := SourceRepository("team/app@registry")
	if err != nil {
		t.Fatal(err)
	}
	if repo.RegistryStr() != "registry" || repo.RepositoryStr() != "team/app" {
		t.Errorf("got registry %q, repository %q", repo.RegistryStr(), repo.RepositoryStr())
	}
}
