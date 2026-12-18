package pull

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/blobstore"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

type pullBlob struct {
	mediaType types.MediaType
	data      []byte
	body      []byte // Optional GET payload; keep the original Content-Length and digest.
	gets      atomic.Int32
	fail      bool
}

// Serve a digest-pinned pull entirely in process. Count GETs, not HEADs or store writes.
type pullRegistry map[string]*pullBlob

func (r pullRegistry) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	digest := path.Base(req.URL.Path)
	b := r[digest]
	if b != nil && req.Method == http.MethodGet {
		b.gets.Add(1)
	}
	switch {
	case req.URL.Path == "/v2/":
		w.WriteHeader(http.StatusOK)
	case b == nil || b.fail:
		http.NotFound(w, req)
	default:
		w.Header().Set("Content-Type", string(b.mediaType))
		w.Header().Set("Docker-Content-Digest", digest)
		w.Header().Set("Content-Length", strconv.Itoa(len(b.data)))
		if req.Method == http.MethodGet {
			data := b.data
			if b.body != nil {
				data = b.body
			}
			w.Write(data)
		}
	}
	resp := w.Result()
	resp.Request = req
	return resp, nil
}

func (r pullRegistry) add(t *testing.T, media types.MediaType, value any) v1.Descriptor {
	t.Helper()
	data, ok := value.([]byte)
	if !ok {
		var err error
		data, err = json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
	}
	h, size, err := v1.SHA256(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	r[h.String()] = &pullBlob{mediaType: media, data: data}
	return v1.Descriptor{MediaType: media, Digest: h, Size: size}
}

func (r pullRegistry) fixture(t *testing.T, repeated bool, armSizeDelta int64) (root, shared v1.Descriptor) {
	layer := func(name string) v1.Descriptor {
		var buf bytes.Buffer
		w := tar.NewWriter(&buf)
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return r.add(t, types.OCIUncompressedLayer, buf.Bytes())
	}
	shared = layer("shared")
	image := func(arch string, top v1.Descriptor, diffID v1.Hash) v1.Descriptor {
		cfg := r.add(t, types.OCIConfigJSON, v1.ConfigFile{
			OS: "linux", Architecture: arch,
			RootFS: v1.RootFS{Type: "layers", DiffIDs: []v1.Hash{shared.Digest, diffID}},
		})
		desc := r.add(t, types.OCIManifestSchema1, v1.Manifest{
			SchemaVersion: 2, MediaType: types.OCIManifestSchema1,
			Config: cfg, Layers: []v1.Descriptor{shared, top},
		})
		desc.Platform = &v1.Platform{OS: "linux", Architecture: arch}
		return desc
	}
	if repeated {
		return image("amd64", shared, shared.Digest), shared
	}
	// The top layers have the same DiffID but distinct wire digests. Both
	// must be fetched, while the shared base needs only one transfer.
	plain := layer("top")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(r[plain.Digest.String()].data); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	compressed := r.add(t, types.OCILayer, buf.Bytes())
	amd := image("amd64", plain, plain.Digest)
	// The same blob can have different descriptor annotations in each manifest.
	shared.Annotations = map[string]string{"example.com/role": "base"}
	shared.Size += armSizeDelta
	arm := image("arm64", compressed, plain.Digest)
	return r.add(t, types.OCIImageIndex, v1.IndexManifest{
		SchemaVersion: 2, MediaType: types.OCIImageIndex, Manifests: []v1.Descriptor{amd, arm},
	}), shared
}

func TestPullSharedLayers(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	for _, tc := range []struct {
		name, handling  string
		workers         int
		repeated, retry bool
	}{
		{"index/serial", "eager", 1, false, false},
		{"index/parallel", "eager", 4, false, false},
		{"index/shallow", "shallow", 2, false, false},
		{"index/lazy", "lazy", 2, false, false},
		{"index/retry", "eager", 2, false, true},
		{"repeated in one image", "eager", 2, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := pullRegistry{}
			root, shared := r.fixture(t, tc.repeated, 0)
			store := blobstore.New(t.TempDir())
			if err := store.Init(); err != nil {
				t.Fatal(err)
			}
			pull := func() error {
				return pullFromRegistry(t.Context(), "registry.example", "demo", "", root.Digest.String(),
					store, r, tc.handling, tc.workers, nil, nil, referrerDiscovery{})
			}
			if tc.retry {
				b := r[shared.Digest.String()]
				b.fail = true
				if err := pull(); err == nil || b.gets.Load() == 0 || store.Exists(shared.Digest.String()) {
					t.Fatalf("failed shared layer must fail the pull without storing the blob: %v", err)
				}
				b.fail = false
				b.gets.Store(0)
			}
			if err := pull(); err != nil {
				t.Fatal(err)
			}
			for digest, b := range r {
				if b.mediaType.IsLayer() {
					if tc.handling != "eager" {
						if b.gets.Load() != 0 || store.Exists(digest) {
							t.Errorf("%s pull fetched or stored layer %s", tc.handling, digest)
						}
						continue
					}
					// On retry the private layers may already be present.
					if got := b.gets.Load(); got != 1 && (!tc.retry || digest == shared.Digest.String()) {
						t.Errorf("GETs for layer %s = %d, want 1", digest, got)
					}
				}
				// Check the original index and manifests too, including repeated descriptors.
				got, err := store.ReadSmall(digest)
				if err != nil || !bytes.Equal(got, b.data) {
					t.Errorf("stored %s differs from registry: %v", digest, err)
				}
			}
		})
	}
}

func TestPullSharedLayersInvalidTransfers(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	for _, tc := range []struct {
		name         string
		armSizeDelta int64
		body         func([]byte) []byte
		wantGETs     int32
		wantErr      string
	}{
		{"truncated body", 0, func(data []byte) []byte { return data[:len(data)/2] }, 1, "writing layer"},
		{"corrupt body", 0, func(data []byte) []byte { return make([]byte, len(data)) }, 1, "writing layer"},
		// Separate manifests ensure each occurrence retains its own size check.
		{"conflicting sizes", 1, nil, 2, "Content-Length"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := pullRegistry{}
			root, shared := r.fixture(t, false, tc.armSizeDelta)
			digest := shared.Digest.String()
			b := r[digest]
			if tc.body != nil {
				b.body = tc.body(b.data)
			}
			store := blobstore.New(t.TempDir())
			if err := store.Init(); err != nil {
				t.Fatal(err)
			}
			err := pullFromRegistry(t.Context(), "registry.example", "demo", "", root.Digest.String(),
				store, r, "eager", 2, nil, nil, referrerDiscovery{})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("pull error = %v, want %q", err, tc.wantErr)
			}
			if got := b.gets.Load(); got != tc.wantGETs {
				t.Errorf("shared layer GETs = %d, want %d", got, tc.wantGETs)
			}
			if tc.body != nil && store.Exists(digest) {
				t.Error("stored the failed shared transfer")
			}
			// A sibling may have succeeded. Inspect disk directly: ReadSmall
			// removes corrupt blobs, and would miss leaked temporary files.
			dir := filepath.Dir(store.Path(digest))
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				want := r["sha256:"+entry.Name()]
				data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
				if err != nil || want == nil || !bytes.Equal(data, want.data) {
					t.Errorf("unexpected or incomplete blob %s: %v", entry.Name(), err)
				}
			}
		})
	}
}

func TestPullSharedLayersFiltered(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	r := pullRegistry{}
	root, _ := r.fixture(t, false, 0)
	filters, err := parsePlatforms([]string{"linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}
	store := blobstore.New(t.TempDir())
	if err := store.Init(); err != nil {
		t.Fatal(err)
	}
	if err := pullFromRegistry(t.Context(), "registry.example", "demo", "", root.Digest.String(),
		store, r, "eager", 2, filters, nil, referrerDiscovery{}); err != nil {
		t.Fatal(err)
	}
	for digest, b := range r {
		switch b.mediaType {
		case types.OCIUncompressedLayer: // shared base and amd64 top
			if b.gets.Load() != 1 || !store.Exists(digest) {
				t.Errorf("expected one transfer of %s", digest)
			}
		case types.OCILayer: // arm64 only
			if b.gets.Load() != 0 || store.Exists(digest) {
				t.Errorf("pulled filtered layer %s", digest)
			}
		}
	}
}

func TestEagerLayersConflictingDescriptors(t *testing.T) {
	r := pullRegistry{}
	base := r.add(t, types.OCIUncompressedLayer, []byte("base"))
	other := r.add(t, types.OCIUncompressedLayer, []byte("other"))
	for _, tc := range []struct {
		name   string
		change func(*v1.Descriptor)
	}{
		{"alternate source", func(d *v1.Descriptor) { d.URLs = []string{"https://cdn.example/base"} }},
		{"inline", func(d *v1.Descriptor) { d.Data = []byte("base") }},
		{"different size", func(d *v1.Descriptor) { d.Size++ }},
		{"unknown size", func(d *v1.Descriptor) { d.Size = -1 }},
		{"missing size", func(d *v1.Descriptor) { d.Size = 0 }},
		{"not a layer", func(d *v1.Descriptor) { d.MediaType = types.OCIConfigJSON }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := base
			tc.change(&changed)
			var candidates []layerTransfer
			var handles []v1.Layer
			for _, d := range []v1.Descriptor{base, other, base, changed, base, other} {
				// Distinct handles make the order and first occurrence observable.
				layer := &struct{ v1.Layer }{}
				handles = append(handles, layer)
				candidates = append(candidates, newLayerTransfer(layer, d, v1.Hash{}))
			}
			// Only the trailing duplicate of other can be skipped.
			if got := eagerLayers(candidates); !slices.Equal(got, handles[:5]) {
				t.Errorf("got %d transfers, want the first five in order", len(got))
			}
		})
	}
}
