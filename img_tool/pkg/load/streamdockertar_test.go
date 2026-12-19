package load

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
)

// testVFS serves a single image (its manifest, config and one layer) out of
// memory, which is all streamDockerTar needs.
type testVFS struct {
	image        registryv1.Image
	manifestHash registryv1.Hash
	blobs        map[registryv1.Hash]registryv1.Layer
}

func newTestVFS(t *testing.T) *testVFS {
	t.Helper()

	img, err := mutate.AppendLayers(empty.Image, static.NewLayer([]byte("hello"), types.OCILayer))
	if err != nil {
		t.Fatalf("building test image: %v", err)
	}
	manifest, err := img.Manifest()
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	rawManifest, err := img.RawManifest()
	if err != nil {
		t.Fatalf("raw manifest: %v", err)
	}
	manifestHash, _, err := registryv1.SHA256(bytes.NewReader(rawManifest))
	if err != nil {
		t.Fatalf("hashing manifest: %v", err)
	}
	rawConfig, err := img.RawConfigFile()
	if err != nil {
		t.Fatalf("raw config: %v", err)
	}

	v := &testVFS{
		image:        img,
		manifestHash: manifestHash,
		blobs: map[registryv1.Hash]registryv1.Layer{
			manifestHash:              static.NewLayer(rawManifest, manifest.MediaType),
			manifest.Config.Digest:    static.NewLayer(rawConfig, manifest.Config.MediaType),
			manifest.Layers[0].Digest: static.NewLayer([]byte("hello"), types.OCILayer),
		},
	}
	return v
}

func (v *testVFS) ImageIndex(registryv1.Hash) (registryv1.ImageIndex, error) {
	return nil, fmt.Errorf("no index in this test VFS")
}

func (v *testVFS) Image(digest registryv1.Hash) (registryv1.Image, error) {
	if digest != v.manifestHash {
		return nil, fmt.Errorf("unknown image %s", digest)
	}
	return v.image, nil
}

func (v *testVFS) Layer(digest registryv1.Hash) (registryv1.Layer, error) {
	layer, ok := v.blobs[digest]
	if !ok {
		return nil, fmt.Errorf("unknown blob %s", digest)
	}
	return layer, nil
}

func (v *testVFS) ManifestBlob(digest registryv1.Hash) (registryv1.Layer, error) {
	return v.Layer(digest)
}

func (v *testVFS) DigestsFromRoot(registryv1.Hash) ([]registryv1.Hash, error) {
	return nil, fmt.Errorf("not needed in this test VFS")
}

func (v *testVFS) SizeOf(digest registryv1.Hash) (int64, error) {
	layer, err := v.Layer(digest)
	if err != nil {
		return 0, err
	}
	return layer.Size()
}

func readTarJSON(t *testing.T, data []byte, path string, dst any) {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		header, err := tr.Next()
		if err != nil {
			t.Fatalf("looking for %s in streamed tar: %v", path, err)
		}
		if header.Name == path {
			if err := json.NewDecoder(tr).Decode(dst); err != nil {
				t.Fatalf("decoding %s: %v", path, err)
			}
			return
		}
	}
}

// TestStreamDockerTarUsesConfiguredName is the end-to-end regression guard for
// the reported bug: a registry with a port must reach the tarball intact, and
// the returned tags and RepoTags keep their original spelling.
func TestStreamDockerTarUsesConfiguredName(t *testing.T) {
	const tagAndDigest = "demo:dev@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name                  string
		registry              string
		repository            string
		tags                  []string
		want                  []string
		wantDockerStorageName string
	}{
		{
			name:                  "registry with a port",
			registry:              "docker.mycompany.tld:1234",
			repository:            "foo",
			tags:                  []string{"latest"},
			want:                  []string{"docker.mycompany.tld:1234/foo:latest"},
			wantDockerStorageName: "docker.mycompany.tld:1234/foo:latest",
		},
		{
			name:                  "bare name is not expanded to docker.io/library",
			tags:                  []string{"funny_name:sideloaded"},
			want:                  []string{"funny_name:sideloaded"},
			wantDockerStorageName: "docker.io/library/funny_name:sideloaded",
		},
		{
			name:                  "nested name does not acquire library namespace",
			tags:                  []string{"team/sub/demo:dev"},
			want:                  []string{"team/sub/demo:dev"},
			wantDockerStorageName: "docker.io/team/sub/demo:dev",
		},
		{
			name:                  "tag and digest are not qualified",
			tags:                  []string{tagAndDigest},
			want:                  []string{tagAndDigest},
			wantDockerStorageName: tagAndDigest,
		},
		{
			name:                  "untagged name gets the default tag",
			tags:                  []string{"funny_name"},
			want:                  []string{"funny_name:latest"},
			wantDockerStorageName: "docker.io/library/funny_name:latest",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vfs := newTestVFS(t)
			l := NewBuilder(vfs).Build()

			op := api.IndexedLoadDeployOperation{
				LoadDeployOperation: api.LoadDeployOperation{
					BaseCommandOperation: api.BaseCommandOperation{
						Command:  "load",
						RootKind: "manifest",
						Root:     api.Descriptor{Digest: vfs.manifestHash.String()},
						Manifests: []api.ManifestDeployInfo{{
							Descriptor: api.Descriptor{Digest: vfs.manifestHash.String()},
						}},
					},
					Registry:   tc.registry,
					Repository: tc.repository,
					Tags:       tc.tags,
				},
			}

			for _, daemon := range []string{"docker", "tar", "podman", "generic", "containerization"} {
				op.Daemon = daemon
				var buf bytes.Buffer
				tags, err := l.streamDockerTar(context.Background(), op, &buf)
				if err != nil {
					t.Fatalf("%s: streamDockerTar: %v", daemon, err)
				}
				if !slices.Equal(tags, tc.want) {
					t.Errorf("%s: returned tags = %v, want %v", daemon, tags, tc.want)
				}
				var entries []struct{ RepoTags []string }
				readTarJSON(t, buf.Bytes(), "manifest.json", &entries)
				if len(entries) != 1 || !slices.Equal(entries[0].RepoTags, tc.want) {
					t.Errorf("%s: manifest.json entries = %v, want RepoTags %v", daemon, entries, tc.want)
				}
				var idx registryv1.IndexManifest
				readTarJSON(t, buf.Bytes(), "index.json", &idx)
				want := tc.want[0]
				if daemon == "docker" || daemon == "tar" {
					want = tc.wantDockerStorageName
				}
				if len(idx.Manifests) != 1 || idx.Manifests[0].Annotations[api.AnnotationContainerdImageName] != want {
					t.Errorf("%s: want containerd name %q, got %v", daemon, want, idx.Manifests)
				}
			}
		})
	}
}

// TestStreamDockerTarRejectsInvalidName verifies the load path refuses a name no
// daemon could resolve instead of writing it into the tarball.
func TestStreamDockerTarRejectsInvalidName(t *testing.T) {
	vfs := newTestVFS(t)
	l := NewBuilder(vfs).Build()

	op := api.IndexedLoadDeployOperation{
		LoadDeployOperation: api.LoadDeployOperation{
			BaseCommandOperation: api.BaseCommandOperation{
				Command:  "load",
				RootKind: "manifest",
				Root:     api.Descriptor{Digest: vfs.manifestHash.String()},
				Manifests: []api.ManifestDeployInfo{{
					Descriptor: api.Descriptor{Digest: vfs.manifestHash.String()},
				}},
			},
			Registry:   "docker.mycompany.tld:1234",
			Repository: "foo",
			Tags:       []string{"no spaces allowed"},
			Daemon:     "docker",
		},
	}

	var buf bytes.Buffer
	if _, err := l.streamDockerTar(context.Background(), op, &buf); err == nil {
		t.Fatal("streamDockerTar accepted an invalid image reference")
	}
}
