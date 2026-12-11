package progress

import (
	"math"
	"slices"
	"sync"
	"sync/atomic"
)

// Blobs tracks the progress of blob uploads per destination repository, so
// that the row of every image being pushed can show a byte bar of its own,
// even though go-containerregistry only reports the bytes of all of a pusher's
// uploads as one sum.
//
// It is fed from two sides:
//
//   - ReadObserver counts the bytes read from a blob for its upload (see
//     deployvfs.VFS.WithReadObserver).
//   - The registry transport reports existing blobs and manifests, mounts,
//     and completed uploads (see registryopts.BlobObserver).
//
// A task then takes its bytes from the blobs of its image (see TrackBlobs). A
// blob several images in one repository share is uploaded once, and moves the
// bar of every one of them, as each of them needs it.
//
// Repositories are named with their registry host, the way the transport sees
// them ("reg.example.com/team/app", see registryopts.BlobRepository): the same
// repository path in two registries is two uploads.
//
// A nil *Blobs is valid and tracks nothing, which is what NewBlobs returns when
// progress is not rendered as bars.
type Blobs struct {
	mu        sync.Mutex
	blobs     map[blobKey]*blobProgress
	manifests map[blobKey][]*blobProgress
	// moved is the number of bytes read for uploads, less those of attempts
	// that were retried: the bytes that actually moved, which is what the
	// transfer rate of a batch is computed from.
	moved atomic.Int64
}

type blobKey struct {
	repository string
	digest     string
}

type blobProgress struct {
	mu        sync.Mutex
	opening   uint64 // identifies the current upload attempt
	read      int64  // bytes read from this opening
	present   bool   // the registry has the blob
	committed bool   // this push successfully uploaded it
}

// open starts a new opening of the blob, taking the bytes of the previous one
// back from moved, and returns the function counting the reads of the new one.
func (p *blobProgress) open(moved *atomic.Int64) func(n int64) {
	p.mu.Lock()
	p.opening++
	opening := p.opening
	p.committed = false
	moved.Add(-p.read)
	p.read = 0
	p.mu.Unlock()
	return func(n int64) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.opening != opening {
			return
		}
		p.read += n
		moved.Add(n)
	}
}

// NewBlobs returns a tracker for the blob uploads of one push, or nil outside
// of ModeBar.
func NewBlobs() *Blobs {
	if CurrentMode() != ModeBar {
		return nil
	}
	return &Blobs{blobs: map[blobKey]*blobProgress{}, manifests: map[blobKey][]*blobProgress{}}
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

// BlobPresent reports that the repository (registry host and repository path)
// has the blob without its bytes being uploaded there.
func (b *Blobs) BlobPresent(repository, digest string) {
	if b == nil {
		return
	}
	p := b.get(repository, digest)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.present = true
	if !p.committed {
		// A retry can find the blob without reopening it. Retire the failed
		// reader even if it is still draining in the background.
		p.opening++
		b.moved.Add(-p.read)
		p.read = 0
	}
}

// BlobCommitted records a successful upload. A later existence check must
// not take its bytes back from the transfer rate.
func (b *Blobs) BlobCommitted(repository, digest string) {
	if b == nil {
		return
	}
	p := b.get(repository, digest)
	p.mu.Lock()
	p.committed = true
	p.present = true
	p.mu.Unlock()
}

// TrackManifest records which blobs a manifest HEAD can account for when
// go-containerregistry skips the dependencies of an existing image.
func (b *Blobs) TrackManifest(repository, digest string, digests []string) {
	if b == nil {
		return
	}
	entries := make([]*blobProgress, len(digests))
	for i, d := range digests {
		entries[i] = b.get(repository, d)
	}
	b.mu.Lock()
	b.manifests[blobKey{repository, digest}] = entries
	b.mu.Unlock()
}

// ManifestPresent completes the known blobs of an existing manifest. Another
// image may still be uploading a shared layer, so leave its reader alone.
func (b *Blobs) ManifestPresent(repository, digest string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	entries := b.manifests[blobKey{repository, digest}]
	b.mu.Unlock()
	for _, p := range entries {
		p.mu.Lock()
		p.present = true
		p.mu.Unlock()
	}
}

// ReadObserver returns the observer of the bytes read from blobs for their
// upload to repository (registry host and repository path), or nil if b is
// nil. Each opening of a blob starts its count over: go-containerregistry
// reopens a blob to retry its upload, and the bytes of the failed attempt are
// not there - nor are those its reader may still report once it was replaced.
func (b *Blobs) ReadObserver(repository string) func(digest string) func(n int64) {
	if b == nil {
		return nil
	}
	return func(digest string) func(int64) {
		return b.get(repository, digest).open(&b.moved)
	}
}

// blobSet is the blobs a task takes its bytes from.
type blobSet struct {
	entries []blobSetEntry
}

type blobSetEntry struct {
	p       *blobProgress
	size    int64
	opening uint64
	initial int64
}

// start snapshots the reads already credited to earlier tags. A retry
// starts at zero, so the snapshot only applies to the same opening.
func (s *blobSet) start() {
	for i := range s.entries {
		e := &s.entries[i]
		e.p.mu.Lock()
		e.opening, e.initial = e.p.opening, e.p.read
		e.p.mu.Unlock()
	}
}

// progress returns the bytes of the set that are complete, and those of them
// that were read for an upload since the task started.
func (s *blobSet) progress() (complete, moved int64) {
	for _, e := range s.entries {
		e.p.mu.Lock()
		read, opening, present := min(e.p.read, e.size), e.p.opening, e.p.present
		e.p.mu.Unlock()
		if present {
			complete += e.size
		} else {
			complete += read
		}
		if opening == e.opening {
			read -= min(e.initial, read)
		}
		moved += read
	}
	return complete, moved
}

// TrackBlobs makes the task's bytes those of the blobs with digests and sizes
// in repository (registry host and repository path), as tracked by b: its row
// gets a byte bar, filled as the blobs are uploaded or found to be there
// already, and the bytes read for them count towards its batch's transfer
// rate. A digest listed more than once counts once. It does nothing if b is
// nil, and leaves the row without a byte bar if a size is negative or the
// sizes add up to more than an int64 holds - the sizes come from descriptors.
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
		size := sizes[i]
		if size < 0 || size > math.MaxInt64-total {
			return
		}
		set.entries = append(set.entries, blobSetEntry{p: b.get(repository, digest), size: size})
		total += size
	}
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	t.blobs = set
	t.hasBytes = true
	t.total.Store(total)
	if !slices.ContainsFunc(t.batch.blobs, func(bb batchBlobs) bool { return bb.blobs == b }) {
		t.batch.blobs = append(t.batch.blobs, batchBlobs{blobs: b, started: t.s.now()})
	}
}
