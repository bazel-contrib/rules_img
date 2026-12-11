package progress

import (
	"sync"
	"sync/atomic"
)

// Blobs tracks the progress of blob uploads per destination repository, so
// that the row of every image being pushed can show a byte bar of its own,
// even though go-containerregistry only reports the bytes of all of a pusher's
// uploads as one sum.
//
// It is fed from two sides, neither of which knows about images:
//
//   - ReadObserver counts the bytes read from a blob for its upload (see
//     deployvfs.VFS.WithReadObserver).
//   - BlobPresent completes a blob that needs no upload, because the registry
//     already has it or mounted it from another repository (it implements
//     registryopts.BlobObserver).
//
// A task then takes its bytes from the blobs of its image (see TrackBlobs). A
// blob several images in one repository share is uploaded once, and moves the
// bar of every one of them, as each of them needs it.
//
// A nil *Blobs is valid and tracks nothing, which is what NewBlobs returns when
// progress is not rendered as bars.
type Blobs struct {
	mu    sync.Mutex
	blobs map[blobKey]*blobProgress
}

type blobKey struct {
	repository string
	digest     string
}

type blobProgress struct {
	// read is the number of bytes read from the blob since it was last opened.
	read    atomic.Int64
	present atomic.Bool
}

// NewBlobs returns a tracker for the blob uploads of one push, or nil outside
// of ModeBar.
func NewBlobs() *Blobs {
	if CurrentMode() != ModeBar {
		return nil
	}
	return &Blobs{blobs: map[blobKey]*blobProgress{}}
}

func (b *Blobs) get(repository, digest string) *blobProgress {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := blobKey{repository: repository, digest: digest}
	p, ok := b.blobs[key]
	if !ok {
		p = &blobProgress{}
		b.blobs[key] = p
	}
	return p
}

// BlobPresent reports that the repository has the blob without its bytes being
// uploaded there.
func (b *Blobs) BlobPresent(repository, digest string) {
	if b == nil {
		return
	}
	b.get(repository, digest).present.Store(true)
}

// ReadObserver returns the observer of the bytes read from blobs for their
// upload to repository, or nil if b is nil. Each opening of a blob starts its
// count over: go-containerregistry reopens a blob to retry its upload, and the
// bytes of the failed attempt are not there.
func (b *Blobs) ReadObserver(repository string) func(digest string) func(n int64) {
	if b == nil {
		return nil
	}
	return func(digest string) func(int64) {
		p := b.get(repository, digest)
		p.read.Store(0)
		return func(n int64) { p.read.Add(n) }
	}
}

// blobSet is the blobs a task takes its bytes from.
type blobSet struct {
	entries []blobSetEntry
}

type blobSetEntry struct {
	p    *blobProgress
	size int64
}

// progress returns the bytes of the set that are complete, and those of them
// that were read for an upload rather than found at the destination.
func (s *blobSet) progress() (complete, moved int64) {
	for _, e := range s.entries {
		if e.p.present.Load() {
			complete += e.size
			continue
		}
		read := min(e.p.read.Load(), e.size)
		complete += read
		moved += read
	}
	return complete, moved
}

// TrackBlobs makes the task's bytes those of the blobs with digests and sizes
// in repository, as tracked by b: its row gets a byte bar, filled as the blobs
// are uploaded or found to be there already. A digest listed more than once
// counts once. It does nothing if b is nil.
func (t *Task) TrackBlobs(b *Blobs, repository string, digests []string, sizes []int64) {
	if t == nil || b == nil {
		return
	}
	if len(digests) != len(sizes) {
		panic("TrackBlobs: digests and sizes length mismatch")
	}
	set := &blobSet{}
	seen := make(map[string]bool, len(digests))
	var total int64
	for i, digest := range digests {
		if seen[digest] {
			continue
		}
		seen[digest] = true
		set.entries = append(set.entries, blobSetEntry{p: b.get(repository, digest), size: sizes[i]})
		total += sizes[i]
	}
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	t.blobs = set
	t.hasBytes = true
	t.total.Store(total)
}
