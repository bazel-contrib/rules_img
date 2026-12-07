package deployvfs

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"testing"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/cas"
)

// countingCAS reports the digests in missing as absent and counts lookups.
type countingCAS struct {
	missing map[string]bool
	calls   int
	looked  int
}

func (c *countingCAS) FindMissingBlobs(_ context.Context, digests []cas.Digest) ([]cas.Digest, error) {
	c.calls++
	c.looked += len(digests)
	var out []cas.Digest
	for _, d := range digests {
		if c.missing["sha256:"+hex.EncodeToString(d.Hash)] {
			out = append(out, d)
		}
	}
	return out, nil
}

func (c *countingCAS) ReadBlob(context.Context, cas.Digest) ([]byte, error) { return nil, nil }

func (c *countingCAS) ReaderForBlob(context.Context, cas.Digest) (io.ReadCloser, error) {
	return io.NopCloser(nilReader{}), nil
}

func (c *countingCAS) ReaderForBlobs(context.Context, []cas.Digest) (io.ReadCloser, error) {
	return io.NopCloser(nilReader{}), nil
}

func testDigest(i int) string {
	return fmt.Sprintf("sha256:%064x", i)
}

func TestPrefetchCASPresenceBatchesLookups(t *testing.T) {
	// 3 images sharing a base layer, 2,500 distinct blobs in all: more than
	// one batch, with repeats that must be looked up once.
	var ops []api.BaseCommandOperation
	next := 1
	shared := api.LayerBlob{Descriptor: api.Descriptor{Digest: testDigest(0), Size: 1}}
	for i := 0; i < 3; i++ {
		manifest := api.ManifestDeployInfo{
			Descriptor: api.Descriptor{Digest: testDigest(next), Size: 1},
			Config:     api.Descriptor{Digest: testDigest(next + 1), Size: 1},
			LayerBlobs: []api.LayerBlob{shared},
		}
		next += 2
		for j := 0; j < 831; j++ {
			manifest.LayerBlobs = append(manifest.LayerBlobs, api.LayerBlob{Descriptor: api.Descriptor{Digest: testDigest(next), Size: 1}})
			next++
		}
		ops = append(ops, api.BaseCommandOperation{Command: "push", RootKind: "manifest", Manifests: []api.ManifestDeployInfo{manifest}})
	}
	absent := testDigest(42)
	reader := &countingCAS{missing: map[string]bool{absent: true}}
	b := NewBuilder(api.DeployManifest{})
	b.casReader = reader

	b.prefetchCASPresence(ops)
	if reader.calls != 3 || reader.looked != next {
		t.Fatalf("got %d lookups of %d digests, want 3 of %d", reader.calls, reader.looked, next)
	}

	if _, err := b.layerFromCAS(api.Descriptor{Digest: testDigest(7), Size: 1}); err != nil {
		t.Errorf("present layer: %v", err)
	}
	if _, err := b.layerFromCAS(api.Descriptor{Digest: absent, Size: 1}); err == nil {
		t.Error("missing layer resolved from the CAS")
	}
	if reader.calls != 3 {
		t.Errorf("resolving prefetched blobs made %d more lookups", reader.calls-3)
	}

	// A digest the prefetch did not cover is still looked up on its own.
	if _, err := b.layerFromCAS(api.Descriptor{Digest: testDigest(next + 10), Size: 1}); err != nil {
		t.Errorf("unprefetched layer: %v", err)
	}
	if reader.calls != 4 {
		t.Errorf("got %d lookups, want 4", reader.calls)
	}
}
