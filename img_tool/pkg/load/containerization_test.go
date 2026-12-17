package load

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/containerization"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/progress"
)

// memVFS serves images, indexes and their blobs out of memory.
type memVFS struct {
	images  map[registryv1.Hash]registryv1.Image
	indexes map[registryv1.Hash]registryv1.ImageIndex
	blobs   map[registryv1.Hash]registryv1.Layer
}

func newMemVFS() *memVFS {
	return &memVFS{
		images:  map[registryv1.Hash]registryv1.Image{},
		indexes: map[registryv1.Hash]registryv1.ImageIndex{},
		blobs:   map[registryv1.Hash]registryv1.Layer{},
	}
}

// testImage builds a linux/<arch> OCI image with one layer per content.
func testImage(t *testing.T, arch string, layers ...string) registryv1.Image {
	t.Helper()
	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	for _, content := range layers {
		var err error
		img, err = mutate.AppendLayers(img, static.NewLayer([]byte(content), types.OCILayer))
		if err != nil {
			t.Fatal(err)
		}
	}
	cf, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cf = cf.DeepCopy()
	cf.OS, cf.Architecture = "linux", arch
	img, err = mutate.ConfigFile(img, cf)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func (v *memVFS) addImage(t *testing.T, img registryv1.Image) registryv1.Hash {
	t.Helper()
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	rawManifest, err := img.RawManifest()
	if err != nil {
		t.Fatal(err)
	}
	rawConfig, err := img.RawConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	v.images[digest] = img
	v.blobs[digest] = static.NewLayer(rawManifest, manifest.MediaType)
	v.blobs[manifest.Config.Digest] = static.NewLayer(rawConfig, manifest.Config.MediaType)
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	for _, layer := range layers {
		d, err := layer.Digest()
		if err != nil {
			t.Fatal(err)
		}
		v.blobs[d] = layer
	}
	return digest
}

func (v *memVFS) addIndex(t *testing.T, images map[string]registryv1.Image) registryv1.Hash {
	t.Helper()
	var adds []mutate.IndexAddendum
	for _, arch := range slices.Sorted(func(yield func(string) bool) {
		for arch := range images {
			if !yield(arch) {
				return
			}
		}
	}) {
		img := images[arch]
		v.addImage(t, img)
		adds = append(adds, mutate.IndexAddendum{
			Add:        img,
			Descriptor: registryv1.Descriptor{Platform: &registryv1.Platform{OS: "linux", Architecture: arch}},
		})
	}
	idx := mutate.AppendManifests(mutate.IndexMediaType(empty.Index, types.OCIImageIndex), adds...)
	digest, err := idx.Digest()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := idx.RawManifest()
	if err != nil {
		t.Fatal(err)
	}
	v.indexes[digest] = idx
	v.blobs[digest] = static.NewLayer(raw, types.OCIImageIndex)
	return digest
}

func (v *memVFS) ImageIndex(digest registryv1.Hash) (registryv1.ImageIndex, error) {
	if idx, ok := v.indexes[digest]; ok {
		return idx, nil
	}
	return nil, fmt.Errorf("unknown index %s", digest)
}

func (v *memVFS) Image(digest registryv1.Hash) (registryv1.Image, error) {
	if img, ok := v.images[digest]; ok {
		return img, nil
	}
	return nil, fmt.Errorf("unknown image %s", digest)
}

func (v *memVFS) Layer(digest registryv1.Hash) (registryv1.Layer, error) {
	if blob, ok := v.blobs[digest]; ok {
		return blob, nil
	}
	return nil, fmt.Errorf("unknown blob %s", digest)
}

func (v *memVFS) ManifestBlob(digest registryv1.Hash) (registryv1.Layer, error) {
	return v.Layer(digest)
}

func (v *memVFS) DigestsFromRoot(registryv1.Hash) ([]registryv1.Hash, error) {
	return nil, fmt.Errorf("not implemented")
}

func (v *memVFS) SizeOf(digest registryv1.Hash) (int64, error) {
	blob, err := v.Layer(digest)
	if err != nil {
		return 0, err
	}
	return blob.Size()
}

func (v *memVFS) loadOp(t *testing.T, root registryv1.Hash, tags ...string) api.IndexedLoadDeployOperation {
	t.Helper()
	blob, err := v.Layer(root)
	if err != nil {
		t.Fatal(err)
	}
	mediaType, err := blob.MediaType()
	if err != nil {
		t.Fatal(err)
	}
	size, err := blob.Size()
	if err != nil {
		t.Fatal(err)
	}
	kind := "manifest"
	if _, ok := v.indexes[root]; ok {
		kind = "index"
	}
	return api.IndexedLoadDeployOperation{LoadDeployOperation: api.LoadDeployOperation{
		BaseCommandOperation: api.BaseCommandOperation{
			Command:  "load",
			RootKind: kind,
			Root:     api.Descriptor{MediaType: string(mediaType), Digest: root.String(), Size: size},
		},
		Tags:   tags,
		Daemon: "containerization",
	}}
}

// fakeDaemon stands in for the container daemon's content and image store.
// Like ContentStore.completeIngestSession it moves every file of an ingest
// directory into the store unless the store has it, and like
// ImageStore.ImportOperation it only registers a root whose graph is in the
// content store, tolerating absent child manifests of an index.
type fakeDaemon struct {
	t *testing.T

	mu       sync.Mutex
	content  map[string][]byte
	sessions map[string]string
	images   map[string]ocispec.Descriptor
	nextID   int

	ingested  [][]string // blob digests committed by each completed session
	cancelled int
	cancelErr error // returned by CancelIngest
	loads     int   // image loads (one per distinct root)
	tags      int   // image tags (further names of a root)
	closed    bool
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	return &fakeDaemon{
		t:        t,
		content:  map[string][]byte{},
		sessions: map[string]string{},
		images:   map[string]ocispec.Descriptor{},
	}
}

func (d *fakeDaemon) connect(context.Context) (containerizationStore, error) { return d, nil }

func (d *fakeDaemon) ContentPath(_ context.Context, digest string) (string, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.content[digest]; ok {
		return "/content/blobs/" + digest, true, nil
	}
	return "", false, nil
}

func (d *fakeDaemon) StartIngest(context.Context) (string, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nextID++
	id := fmt.Sprintf("session-%d", d.nextID)
	dir := filepath.Join(d.t.TempDir(), id)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", "", err
	}
	d.sessions[id] = dir
	return id, dir, nil
}

func (d *fakeDaemon) CompleteIngest(_ context.Context, id string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	dir, ok := d.sessions[id]
	if !ok {
		return nil, fmt.Errorf("invalid session id %s", id)
	}
	delete(d.sessions, id)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names, committed []string
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		names = append(names, e.Name())
		digest := "sha256:" + e.Name()
		if _, exists := d.content[digest]; !exists {
			d.content[digest] = data
			committed = append(committed, digest)
		}
	}
	slices.Sort(committed)
	d.ingested = append(d.ingested, committed)
	return names, os.RemoveAll(dir)
}

func (d *fakeDaemon) CancelIngest(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cancelErr != nil {
		return d.cancelErr
	}
	if dir, ok := d.sessions[id]; ok {
		delete(d.sessions, id)
		d.cancelled++
		return os.RemoveAll(dir)
	}
	return nil
}

func (d *fakeDaemon) LoadArchive(_ context.Context, path string) ([]containerization.ImageDescription, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.loads++
	files := readTarFiles(d.t, path)
	if _, ok := files[ocispec.ImageLayoutFile]; !ok {
		return nil, fmt.Errorf("archive has no %s", ocispec.ImageLayoutFile)
	}
	if len(files) != 2 {
		return nil, fmt.Errorf("archive should only hold oci-layout and index.json, has %v", slices.Sorted(func(yield func(string) bool) {
			for name := range files {
				if !yield(name) {
					return
				}
			}
		}))
	}
	var index ocispec.Index
	if err := json.Unmarshal(files[ocispec.ImageIndexFile], &index); err != nil {
		return nil, err
	}
	// Like ImageStore.load(from:), all entries share one ingest session that
	// every reachable blob is copied into, and copying a blob a second time
	// fails (NSFileWriteFileExistsError in the real daemon).
	copied := map[string]bool{}
	var out []containerization.ImageDescription
	for _, desc := range index.Manifests {
		seen := map[string]bool{}
		if err := d.checkGraph(desc, true, seen); err != nil {
			return nil, err
		}
		for digest := range seen {
			if copied[digest] {
				return nil, fmt.Errorf("%s couldn't be copied to the ingest session because an item with the same name already exists", digest)
			}
			copied[digest] = true
		}
		name, ok := desc.Annotations[containerization.AnnotationImageName]
		if !ok {
			name = "untagged@" + desc.Digest.String() // LocalOCILayoutClient's fallback
		}
		d.images[name] = ocispec.Descriptor{MediaType: desc.MediaType, Digest: desc.Digest, Size: desc.Size}
		out = append(out, containerization.ImageDescription{Reference: name, Descriptor: d.images[name]})
	}
	return out, nil
}

// checkGraph walks the graph below desc, recording in seen every blob the
// daemon's import would copy into its ingest session.
func (d *fakeDaemon) checkGraph(desc ocispec.Descriptor, root bool, seen map[string]bool) error {
	data, ok := d.content[desc.Digest.String()]
	if ok {
		seen[desc.Digest.String()] = true
	} else {
		if !root && (desc.MediaType == ocispec.MediaTypeImageManifest || desc.MediaType == string(types.DockerManifestSchema2)) {
			return nil // absent platform of an index
		}
		return fmt.Errorf("missing content %s", desc.Digest)
	}
	switch desc.MediaType {
	case ocispec.MediaTypeImageIndex, string(types.DockerManifestList):
		var index ocispec.Index
		if err := json.Unmarshal(data, &index); err != nil {
			return err
		}
		for _, child := range index.Manifests {
			if err := d.checkGraph(child, false, seen); err != nil {
				return err
			}
		}
	case ocispec.MediaTypeImageManifest, string(types.DockerManifestSchema2):
		var manifest ocispec.Manifest
		if err := json.Unmarshal(data, &manifest); err != nil {
			return err
		}
		for _, blob := range append([]ocispec.Descriptor{manifest.Config}, manifest.Layers...) {
			if _, ok := d.content[blob.Digest.String()]; !ok {
				return fmt.Errorf("missing content %s", blob.Digest)
			}
			seen[blob.Digest.String()] = true
		}
	}
	return nil
}

func (d *fakeDaemon) TagImage(_ context.Context, existing, newRef string) (containerization.ImageDescription, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tags++
	desc, ok := d.images[existing]
	if !ok {
		return containerization.ImageDescription{}, fmt.Errorf("image %s not found", existing)
	}
	d.images[newRef] = desc
	return containerization.ImageDescription{Reference: newRef, Descriptor: desc}, nil
}

func (d *fakeDaemon) Close() error {
	d.closed = true
	return nil
}

func readTarFiles(t *testing.T, path string) map[string][]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	files := map[string][]byte{}
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[hdr.Name] = data
	}
}

func digestsOf(t *testing.T, hashes ...registryv1.Hash) []string {
	t.Helper()
	var out []string
	for _, h := range hashes {
		out = append(out, h.String())
	}
	slices.Sort(out)
	return out
}

func imageBlobs(t *testing.T, img registryv1.Image) []registryv1.Hash {
	t.Helper()
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	out := []registryv1.Hash{digest, manifest.Config.Digest}
	for _, l := range manifest.Layers {
		out = append(out, l.Digest)
	}
	return out
}

// unsetLoaderBinary unsets LOADER_BINARY for the test, restoring it after.
func unsetLoaderBinary(t *testing.T) {
	t.Setenv("LOADER_BINARY", "")
	os.Unsetenv("LOADER_BINARY")
}

func newContainerizationLoader(v *memVFS, d *fakeDaemon, platforms ...string) *loader {
	l := NewBuilder(v).WithPlatforms(platforms).Build()
	l.connectContainerization = d.connect
	return l
}

func TestContainerizationLoadIsIncremental(t *testing.T) {
	unsetLoaderBinary(t)
	ctx := context.Background()
	v := newMemVFS()
	d := newFakeDaemon(t)

	v1 := testImage(t, "arm64", "base layer", "app v1")
	v1Digest := v.addImage(t, v1)
	tags, err := newContainerizationLoader(v, d).LoadAll(ctx, []api.IndexedLoadDeployOperation{
		v.loadOp(t, v1Digest, "example.com/app:v1", "example.com/app:latest"),
	})
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	if want := []string{"example.com/app:latest", "example.com/app:v1"}; !slices.Equal(tags, want) {
		t.Errorf("loaded tags = %v, want %v", tags, want)
	}
	if want := digestsOf(t, imageBlobs(t, v1)...); len(d.ingested) != 1 || !slices.Equal(d.ingested[0], want) {
		t.Fatalf("first load ingested %v, want one session with %v", d.ingested, want)
	}
	for _, tag := range tags {
		if got := d.images[tag].Digest.String(); got != v1Digest.String() {
			t.Errorf("image %s points at %s, want %s", tag, got, v1Digest)
		}
	}
	if !d.closed {
		t.Error("client was not closed")
	}

	// A new version shares the base layer: only its own blobs are sent.
	v2 := testImage(t, "arm64", "base layer", "app v2")
	v2Digest := v.addImage(t, v2)
	if _, err := newContainerizationLoader(v, d).LoadAll(ctx, []api.IndexedLoadDeployOperation{
		v.loadOp(t, v2Digest, "example.com/app:latest"),
	}); err != nil {
		t.Fatalf("second load: %v", err)
	}
	v2Blobs := imageBlobs(t, v2)
	baseLayer := v2Blobs[2]
	var wantNew []registryv1.Hash
	for _, h := range v2Blobs {
		if h != baseLayer {
			wantNew = append(wantNew, h)
		}
	}
	if want := digestsOf(t, wantNew...); len(d.ingested) != 2 || !slices.Equal(d.ingested[1], want) {
		t.Fatalf("second load ingested %v, want %v", d.ingested[1:], want)
	}
	if got := d.images["example.com/app:latest"].Digest.String(); got != v2Digest.String() {
		t.Errorf("latest points at %s after retag, want %s", got, v2Digest)
	}

	// Loading an image the daemon fully has opens no ingest session at all.
	if _, err := newContainerizationLoader(v, d).LoadAll(ctx, []api.IndexedLoadDeployOperation{
		v.loadOp(t, v1Digest, "example.com/app:v1"),
	}); err != nil {
		t.Fatalf("third load: %v", err)
	}
	if len(d.ingested) != 2 || d.nextID != 2 {
		t.Errorf("reloading a present image started an ingest session (sessions: %d)", d.nextID)
	}
	if d.loads != 3 || d.tags != 1 {
		t.Errorf("image loads = %d, tags = %d; want 3 loads and 1 tag", d.loads, d.tags)
	}
}

// TestContainerizationLoadSharedBlobs loads, in one go as multi_deploy does,
// roots that reach common blobs: the daemon cannot register those from one
// archive.
func TestContainerizationLoadSharedBlobs(t *testing.T) {
	unsetLoaderBinary(t)
	v := newMemVFS()
	d := newFakeDaemon(t)
	app := testImage(t, "arm64", "shared base", "app")
	tool := testImage(t, "arm64", "shared base", "tool")
	appDigest := v.addImage(t, app)
	toolDigest := v.addImage(t, tool)
	// The index contains the app manifest itself.
	indexDigest := v.addIndex(t, map[string]registryv1.Image{"arm64": app})

	_, err := newContainerizationLoader(v, d).LoadAll(context.Background(), []api.IndexedLoadDeployOperation{
		v.loadOp(t, appDigest, "example.com/app:latest", "example.com/app:v1"),
		v.loadOp(t, toolDigest, "example.com/tool:latest"),
		v.loadOp(t, indexDigest, "example.com/app:multiarch"),
		v.loadOp(t, appDigest, "example.com/app:latest", "example.com/app:again"),
	})
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	for name, want := range map[string]registryv1.Hash{
		"example.com/app:latest":    appDigest,
		"example.com/app:v1":        appDigest,
		"example.com/app:again":     appDigest,
		"example.com/tool:latest":   toolDigest,
		"example.com/app:multiarch": indexDigest,
	} {
		if got := d.images[name].Digest.String(); got != want.String() {
			t.Errorf("%s points at %q, want %s", name, got, want)
		}
	}
	// One load per distinct root, a tag for every further name.
	if d.loads != 3 || d.tags != 2 {
		t.Errorf("image loads = %d, tags = %d; want 3 loads and 2 tags", d.loads, d.tags)
	}
	if len(d.ingested) != 1 {
		t.Errorf("ingest sessions = %d, want 1", len(d.ingested))
	}
}

func TestContainerizationLoadIndexSelectsPlatforms(t *testing.T) {
	unsetLoaderBinary(t)
	v := newMemVFS()
	d := newFakeDaemon(t)
	arm64 := testImage(t, "arm64", "arm64 layer")
	amd64 := testImage(t, "amd64", "amd64 layer")
	indexDigest := v.addIndex(t, map[string]registryv1.Image{"arm64": arm64, "amd64": amd64})

	if _, err := newContainerizationLoader(v, d, "linux/arm64").LoadAll(context.Background(), []api.IndexedLoadDeployOperation{
		v.loadOp(t, indexDigest, "example.com/multi:latest"),
	}); err != nil {
		t.Fatalf("load: %v", err)
	}
	want := digestsOf(t, append(imageBlobs(t, arm64), indexDigest)...)
	if len(d.ingested) != 1 || !slices.Equal(d.ingested[0], want) {
		t.Fatalf("ingested %v, want only the index and the arm64 image %v", d.ingested, want)
	}
	if got := d.images["example.com/multi:latest"]; got.Digest.String() != indexDigest.String() || got.MediaType != ocispec.MediaTypeImageIndex {
		t.Errorf("registered %+v, want the index %s", got, indexDigest)
	}
}

// lyingLayer claims the digest of another blob.
type lyingLayer struct {
	registryv1.Layer
	digest registryv1.Hash
}

func (l lyingLayer) Digest() (registryv1.Hash, error) { return l.digest, nil }

func TestContainerizationLoadRejectsCorruptBlob(t *testing.T) {
	unsetLoaderBinary(t)
	v := newMemVFS()
	d := newFakeDaemon(t)
	img := testImage(t, "arm64", "good content")
	digest := v.addImage(t, img)
	layerDigest := imageBlobs(t, img)[2]
	// Same size, different bytes.
	v.blobs[layerDigest] = lyingLayer{Layer: static.NewLayer([]byte("evil content"), types.OCILayer), digest: layerDigest}

	out := captureProgress(t, progress.ModeLog)
	_, err := newContainerizationLoader(v, d).LoadAll(context.Background(), []api.IndexedLoadDeployOperation{
		v.loadOp(t, digest, "example.com/app:latest"),
	})
	if err == nil || !strings.Contains(err.Error(), layerDigest.String()) {
		t.Fatalf("LoadAll() error = %v, want a digest mismatch for %s", err, layerDigest)
	}
	// The manifest and config were staged fine, but nothing was committed.
	if got := out.String(); strings.Contains(got, "loaded blob") {
		t.Errorf("blobs reported as loaded although the ingest session was discarded:\n%s", got)
	}
	if d.cancelled != 1 || len(d.ingested) != 0 || len(d.content) != 0 {
		t.Errorf("corrupt load left state behind: cancelled=%d ingested=%v content=%d", d.cancelled, d.ingested, len(d.content))
	}
	if len(d.images) != 0 {
		t.Errorf("corrupt load registered images: %v", d.images)
	}
}

func TestContainerizationFallsBackToCLI(t *testing.T) {
	v := newMemVFS()
	digest := v.addImage(t, testImage(t, "arm64", "content"))
	ops := []api.IndexedLoadDeployOperation{v.loadOp(t, digest, "example.com/app:latest")}

	t.Run("daemon unreachable", func(t *testing.T) {
		unsetLoaderBinary(t)
		t.Setenv("PATH", t.TempDir()) // no `container` binary
		l := NewBuilder(v).Build()
		l.connectContainerization = func(context.Context) (containerizationStore, error) {
			return nil, fmt.Errorf("xpc connection: Connection invalid")
		}
		_, err := l.LoadAll(context.Background(), ops)
		if err == nil || !strings.Contains(err.Error(), "container not found in PATH") {
			t.Fatalf("LoadAll() error = %v, want the `container image load` fallback", err)
		}
	})

	t.Run("LOADER_BINARY wins", func(t *testing.T) {
		t.Setenv("LOADER_BINARY", "rules-img-test-no-such-loader")
		l := NewBuilder(v).Build()
		l.connectContainerization = func(context.Context) (containerizationStore, error) {
			t.Error("connected to the daemon although LOADER_BINARY is set")
			return nil, fmt.Errorf("unexpected")
		}
		_, err := l.LoadAll(context.Background(), ops)
		if err == nil || !strings.Contains(err.Error(), "rules-img-test-no-such-loader not found in PATH") {
			t.Fatalf("LoadAll() error = %v, want LOADER_BINARY to be used", err)
		}
	})
}

func TestContainerizationLoadReportsFailedCleanup(t *testing.T) {
	unsetLoaderBinary(t)
	v := newMemVFS()
	d := newFakeDaemon(t)
	d.cancelErr = fmt.Errorf("daemon went away")
	img := testImage(t, "arm64", "good content")
	digest := v.addImage(t, img)
	layerDigest := imageBlobs(t, img)[2]
	v.blobs[layerDigest] = lyingLayer{Layer: static.NewLayer([]byte("evil content"), types.OCILayer), digest: layerDigest}

	_, err := newContainerizationLoader(v, d).LoadAll(context.Background(), []api.IndexedLoadDeployOperation{
		v.loadOp(t, digest, "example.com/app:latest"),
	})
	if err == nil || !strings.Contains(err.Error(), layerDigest.String()) || !strings.Contains(err.Error(), "daemon went away") {
		t.Fatalf("LoadAll() error = %v, want both the digest mismatch and the failed cleanup", err)
	}
}

// TestContainerizationLoadNameMovedToAnotherRoot covers a name that a later
// reference in the same load moves to another root: it can no longer be the
// source for tagging its first root.
func TestContainerizationLoadNameMovedToAnotherRoot(t *testing.T) {
	unsetLoaderBinary(t)
	v := newMemVFS()
	d := newFakeDaemon(t)
	a := v.addImage(t, testImage(t, "arm64", "image a"))
	b := v.addImage(t, testImage(t, "arm64", "image b"))

	if _, err := newContainerizationLoader(v, d).LoadAll(context.Background(), []api.IndexedLoadDeployOperation{
		v.loadOp(t, a, "example.com/app:latest"),
		v.loadOp(t, b, "example.com/app:latest"),
		v.loadOp(t, a, "example.com/app:v1"),
		v.loadOp(t, b, "example.com/app:next"),
	}); err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	for name, want := range map[string]registryv1.Hash{
		"example.com/app:latest": b, // the last reference wins
		"example.com/app:v1":     a,
		"example.com/app:next":   b,
	} {
		if got := d.images[name].Digest.String(); got != want.String() {
			t.Errorf("%s points at %q, want %s", name, got, want)
		}
	}
}

func TestContainerizationLoadWithoutName(t *testing.T) {
	unsetLoaderBinary(t)
	v := newMemVFS()
	d := newFakeDaemon(t)
	digest := v.addImage(t, testImage(t, "arm64", "content"))

	tags, err := newContainerizationLoader(v, d).LoadAll(context.Background(), []api.IndexedLoadDeployOperation{
		v.loadOp(t, digest),
	})
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	if len(tags) != 0 {
		t.Errorf("loaded tags = %v, want none", tags)
	}
	if got := d.images["untagged@"+digest.String()].Digest.String(); got != digest.String() {
		t.Errorf("unnamed image not registered: images = %v", d.images)
	}
}

func TestContainerizationLoadIndexDefaultsToAllPlatforms(t *testing.T) {
	unsetLoaderBinary(t)
	v := newMemVFS()
	d := newFakeDaemon(t)
	arm64 := testImage(t, "arm64", "arm64 layer")
	amd64 := testImage(t, "amd64", "amd64 layer")
	indexDigest := v.addIndex(t, map[string]registryv1.Image{"arm64": arm64, "amd64": amd64})

	if _, err := newContainerizationLoader(v, d).LoadAll(context.Background(), []api.IndexedLoadDeployOperation{
		v.loadOp(t, indexDigest, "example.com/multi:latest"),
	}); err != nil {
		t.Fatalf("load: %v", err)
	}
	want := digestsOf(t, append(append(imageBlobs(t, arm64), imageBlobs(t, amd64)...), indexDigest)...)
	if len(d.ingested) != 1 || !slices.Equal(d.ingested[0], want) {
		t.Fatalf("ingested %v, want every platform %v", d.ingested, want)
	}
}

// Preparing a batch may acquire a client, but it must not import anything.
// An error elsewhere in a deployment can prevent Run from being called.
func TestPreparedLoadLifecycle(t *testing.T) {
	unsetLoaderBinary(t)
	t.Setenv("DOCKER_HOST", "tcp://docker.invalid:2376")
	v := newMemVFS()
	a := v.addImage(t, testImage(t, "arm64", "a"))
	b := v.addImage(t, testImage(t, "arm64", "b"))
	op := v.loadOp(t, a, "demo:dev")
	for _, mode := range []string{"conflict", "abort", "run"} {
		t.Run(mode, func(t *testing.T) {
			d := newFakeDaemon(t)
			l := newContainerizationLoader(v, d)
			connects := 0
			l.connectContainerization = func(ctx context.Context) (containerizationStore, error) {
				connects++
				return d.connect(ctx)
			}
			ops := []api.IndexedLoadDeployOperation{op}
			if mode == "conflict" {
				first, second := v.loadOp(t, a, "team/app:dev"), v.loadOp(t, b, "docker.io/team/app:dev")
				first.Daemon, second.Daemon = "docker", "docker"
				ops = append(ops, first, second)
			}
			plan, err := l.Prepare(t.Context(), ops)
			if d.loads != 0 || len(d.ingested) != 0 || connects != 1 {
				t.Fatalf("preparation: %d loads, %d ingests, %d connections", d.loads, len(d.ingested), connects)
			}
			if mode == "conflict" {
				if err == nil || !strings.Contains(err.Error(), "conflicting containerd name") || plan != nil || !d.closed {
					t.Fatalf("failed preparation: err=%v, plan=%v, closed=%t", err, plan, d.closed)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer plan.Close()
			if d.closed {
				t.Fatal("client closed before the deployment")
			}
			if mode == "run" {
				if _, err := plan.Run(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := plan.Run(t.Context()); err == nil {
					t.Fatal("ran twice")
				}
				if d.loads != 1 || connects != 1 {
					t.Fatalf("got %d loads and %d connections", d.loads, connects)
				}
			}
			plan.Close()
			if !d.closed {
				t.Fatal("client not released")
			}
			if _, err := plan.Run(t.Context()); err == nil {
				t.Fatal("ran after close")
			}
		})
	}
}
