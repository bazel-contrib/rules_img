package deployvfs

import (
	"io"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
)

// readCounter is a ReadObserver that counts the bytes read per blob since its
// last opening, and the number of openings.
type readCounter struct {
	mu    sync.Mutex
	read  map[string]int64
	opens map[string]int
}

func newReadCounter() *readCounter {
	return &readCounter{read: map[string]int64{}, opens: map[string]int{}}
}

func (c *readCounter) observe(digest string) func(int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.read[digest] = 0
	c.opens[digest]++
	return func(n int64) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.read[digest] += n
	}
}

func readAll(t *testing.T, open func() (io.ReadCloser, error)) {
	t.Helper()
	rc, err := open()
	if err != nil {
		t.Fatalf("opening layer: %v", err)
	}
	defer rc.Close()
	if _, err := io.Copy(io.Discard, rc); err != nil {
		t.Fatalf("reading layer: %v", err)
	}
}

// TestWithReadObserverCountsReadsOfEveryLayer checks that the layers of a
// read-observing view report the bytes read from them, whether they are plain,
// mountable or raw, and that the VFS they came from doesn't.
func TestWithReadObserverCountsReadsOfEveryLayer(t *testing.T) {
	vfs := planTestVFS(t)
	counter := newReadCounter()
	view := vfs.WithReadObserver(counter.observe)

	// The first blob has a cross-mount hint, so it is a MountableLayer; the
	// second is plain.
	mountable, err := view.Layer(mustHash(t, crossMountDigest))
	if err != nil {
		t.Fatalf("Layer: %v", err)
	}
	if _, ok := mountable.(*remote.MountableLayer); !ok {
		t.Fatalf("Layer returned %T, want *remote.MountableLayer so that go-cr still mounts it", mountable)
	}
	readAll(t, mountable.Compressed)
	plain, err := view.Layer(mustHash(t, secondCrossMountDigest))
	if err != nil {
		t.Fatalf("Layer: %v", err)
	}
	readAll(t, plain.Compressed)
	raw, err := view.RawLayer(mustHash(t, secondCrossMountDigest))
	if err != nil {
		t.Fatalf("RawLayer: %v", err)
	}
	readAll(t, raw.Compressed)

	if got := counter.read[crossMountDigest]; got != 3 {
		t.Errorf("read %d bytes of the mountable layer, want 3", got)
	}
	if got := counter.opens[secondCrossMountDigest]; got != 2 {
		t.Errorf("opened the plain layer %d times, want 2", got)
	}
	// Every opening starts the count over, as an upload retry reads it again.
	if got := counter.read[secondCrossMountDigest]; got != 3 {
		t.Errorf("read %d bytes of the plain layer since its last opening, want 3", got)
	}

	other := newReadCounter()
	_ = vfs.WithReadObserver(other.observe)
	layer, err := vfs.Layer(mustHash(t, secondCrossMountDigest))
	if err != nil {
		t.Fatalf("Layer: %v", err)
	}
	readAll(t, layer.Compressed)
	if len(other.opens) != 0 || counter.opens[secondCrossMountDigest] != 2 {
		t.Error("the VFS a view was made from reports reads too")
	}
}

// TestWithReadObserverLeavesMountOnlyLayersUnread checks that a layer whose
// bytes must not be uploaded still refuses to be read in an observing view.
func TestWithReadObserverLeavesMountOnlyLayersUnread(t *testing.T) {
	counter := newReadCounter()
	view := planTestVFS(t).
		WithCrossMountPlan(CrossMountPlan{
			Sources:   map[string]api.CrossMountSource{secondCrossMountDigest: {Repository: "home"}},
			MountOnly: map[string]struct{}{secondCrossMountDigest: {}},
		}).
		WithReadObserver(counter.observe)
	layer, err := view.Layer(mustHash(t, secondCrossMountDigest))
	if err != nil {
		t.Fatalf("Layer: %v", err)
	}
	if _, err := layer.Compressed(); err == nil {
		t.Error("Compressed() of a mount-only layer succeeded")
	}
	if len(counter.opens) != 0 {
		t.Errorf("a mount-only layer reported reads: %v", counter.opens)
	}
}
