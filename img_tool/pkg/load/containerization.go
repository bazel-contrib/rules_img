package load

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	ocidigest "github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"golang.org/x/sync/errgroup"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/containerization"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/progress"
)

// containerizationConnectTimeout bounds the reachability probe. launchd
// starts the images helper on demand, which can take a few seconds.
const containerizationConnectTimeout = 30 * time.Second

// ingestCleanupTimeout bounds discarding a failed ingest session.
const ingestCleanupTimeout = 10 * time.Second

// ingestCopyBufferSize is the buffer for copying blobs into an ingest session.
const ingestCopyBufferSize = 1 << 20

// containerizationStore is the part of the container daemon an incremental
// load uses; *containerization.Client implements it.
type containerizationStore interface {
	ContentPath(ctx context.Context, digest string) (string, bool, error)
	StartIngest(ctx context.Context) (id, dir string, err error)
	CompleteIngest(ctx context.Context, id string) ([]string, error)
	CancelIngest(ctx context.Context, id string) error
	LoadArchive(ctx context.Context, path string) ([]containerization.ImageDescription, error)
	TagImage(ctx context.Context, existing, newRef string) (containerization.ImageDescription, error)
	Close() error
}

func connectContainerization(ctx context.Context) (containerizationStore, error) {
	ctx, cancel := context.WithTimeout(ctx, containerizationConnectTimeout)
	defer cancel()
	return containerization.Connect(ctx)
}

// containerizationClient returns a client for an incremental load into the
// container daemon, or nil when images should instead be piped to
// `container image load`: when LOADER_BINARY selects a loader explicitly, and
// when the daemon cannot be reached over XPC (including on every platform
// but macOS).
func (l *loader) containerizationClient(ctx context.Context) containerizationStore {
	if _, ok := os.LookupEnv("LOADER_BINARY"); ok {
		return nil
	}
	connect := l.connectContainerization
	if connect == nil {
		connect = connectContainerization
	}
	client, err := connect(ctx)
	if err != nil {
		progress.Fprintf(os.Stderr, "\n\033[33mWARNING: Could not reach the container daemon directly.\033[0m\n%v\n", err)
		progress.Fprintln(os.Stderr, "Falling back to 'container image load', which copies every blob instead of only the missing ones.")
		progress.Fprintln(os.Stderr, "Is the container system running? Start it with 'container system start'.")
		progress.Fprintln(os.Stderr, "")
		return nil
	}
	return client
}

// loadContainerization loads images incrementally into the container daemon:
// blobs missing from its content store are written into an ingest session,
// then every reference is registered in its image store, from OCI layout
// archives that hold no blobs at all.
func (l *loader) loadContainerization(ctx context.Context, store containerizationStore, ops []api.IndexedLoadDeployOperation, blobs []blobWorkItem) ([]string, error) {
	// extra scope to ensure progress stops before printing tags
	{
		ctx, stopProgress := progress.InitProgress(ctx, "loaded")
		ctx, err := declareBlobTrackers(ctx, blobs)
		if err != nil {
			stopProgress()
			return nil, err
		}
		err = ingestBlobs(ctx, store, blobs, defaultWorkers)
		stopProgress()
		if err != nil {
			return nil, fmt.Errorf("ingesting blobs into the container daemon: %w", err)
		}
	}

	type loadedOp struct {
		digest string
		tags   []string
	}
	var (
		refs   []containerization.Reference
		loaded []loadedOp
	)
	for _, op := range ops {
		rootDigest, err := ocidigest.Parse(op.Root.Digest)
		if err != nil {
			return nil, fmt.Errorf("parsing root digest %s: %w", op.Root.Digest, err)
		}
		tags, err := l.tags(op)
		if err != nil {
			return nil, err
		}
		root := ocispec.Descriptor{MediaType: op.Root.MediaType, Digest: rootDigest, Size: op.Root.Size}
		if len(tags) == 0 {
			// Loaded without a name, as `container image load` would.
			refs = append(refs, containerization.Reference{Descriptor: root})
		}
		for _, tag := range tags {
			refs = append(refs, containerization.Reference{Name: tag, Descriptor: root})
		}
		loaded = append(loaded, loadedOp{digest: op.Root.Digest, tags: tags})
	}

	if err := registerImages(ctx, store, refs); err != nil {
		return nil, err
	}

	var loadedTags []string
	for _, op := range loaded {
		progress.Fprintf(os.Stdout, "%s\n", op.digest)
		for _, tag := range op.tags {
			progress.Fprintf(os.Stdout, "%s\n", tag)
		}
		loadedTags = append(loadedTags, op.tags...)
	}
	return loadedTags, nil
}

// registerImages points every reference at its root.
//
// The daemon's image load copies every blob reachable from each entry of an
// archive into one shared ingest session and fails on the second copy of a
// blob, so entries that reach a common blob (two names for one root, or two
// images sharing a layer) cannot share an archive. Each root is therefore
// loaded on its own under its first name, and its other names are added with
// an image tag, which only copies the stored descriptor.
//
// A tag copies whatever its source name points at when it runs, so a name is
// only used as a source while it still points at the root: once a later
// reference renames it to another root, the root is loaded again instead.
func registerImages(ctx context.Context, store containerizationStore, refs []containerization.Reference) error {
	if len(refs) == 0 {
		return nil
	}
	// The daemon opens the archive itself. It runs as the same user, so a
	// private temporary directory is readable to it.
	dir, err := os.MkdirTemp("", "rules_img-containerization-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	type loadedRoot struct {
		source string             // the name the root was loaded under
		stored ocispec.Descriptor // the root as the daemon stored it
	}
	var (
		loaded   = map[ocidigest.Digest]loadedRoot{}
		pointsAt = map[string]ocidigest.Digest{} // the root each name points at
		unnamed  = map[ocidigest.Digest]bool{}
	)
	for _, ref := range refs {
		root := ref.Descriptor.Digest
		if ref.Name == "" {
			if !unnamed[root] {
				if _, err := loadReference(ctx, store, dir, ref); err != nil {
					return err
				}
				unnamed[root] = true
			}
			continue
		}
		if pointsAt[ref.Name] == root {
			continue
		}
		if l, ok := loaded[root]; ok && pointsAt[l.source] == root {
			img, err := store.TagImage(ctx, l.source, ref.Name)
			if err != nil {
				return fmt.Errorf("registering %s with the container daemon: %w", ref.Name, err)
			}
			if img.Reference != ref.Name || img.Descriptor.Digest != l.stored.Digest {
				return fmt.Errorf("registering %s with the container daemon: tagging %s registered %s at %s, expected %s",
					ref.Name, l.source, img.Reference, img.Descriptor.Digest, l.stored.Digest)
			}
		} else {
			stored, err := loadReference(ctx, store, dir, ref)
			if err != nil {
				return err
			}
			loaded[root] = loadedRoot{source: ref.Name, stored: stored}
		}
		pointsAt[ref.Name] = root
	}
	return nil
}

// loadReference registers one reference with an image load of an archive
// holding just that index entry, and returns the root the daemon stored. A
// reference without a name is registered under a name the daemon makes up.
func loadReference(ctx context.Context, store containerizationStore, dir string, ref containerization.Reference) (ocispec.Descriptor, error) {
	label := ref.Name
	if label == "" {
		label = "unnamed image " + ref.Descriptor.Digest.String()
	}
	archivePath := filepath.Join(dir, ref.Descriptor.Digest.Encoded()+".tar")
	f, err := os.Create(archivePath)
	if err != nil {
		return ocispec.Descriptor{}, err
	}
	err = containerization.WriteReferenceArchive(f, []containerization.Reference{ref})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("writing reference archive: %w", err)
	}

	images, err := store.LoadArchive(ctx, archivePath)
	if err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("registering %s with the container daemon: %w", label, err)
	}
	for _, img := range images {
		if img.Reference == ref.Name || (ref.Name == "" && len(images) == 1) {
			return img.Descriptor, nil
		}
	}
	return ocispec.Descriptor{}, fmt.Errorf("registering %s with the container daemon: the image load did not register it", label)
}

// ingestBlobs writes the blobs the content store lacks into one ingest
// session and commits it. Nothing is committed unless every blob is written
// and verified.
func ingestBlobs(ctx context.Context, store containerizationStore, blobs []blobWorkItem, workers int) (err error) {
	present := make([]bool, len(blobs))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(workers)
	for i, blob := range blobs {
		g.Go(func() error {
			digest, size, err := blobDigestAndSize(blob)
			if err != nil {
				return err
			}
			_, found, err := store.ContentPath(gctx, digest.String())
			if err != nil {
				return fmt.Errorf("looking up %s: %w", digest, err)
			}
			if found {
				present[i] = true
				return progress.CompletedWriter(gctx, size, digest.String())
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}

	var missing []blobWorkItem
	for i, blob := range blobs {
		if !present[i] {
			missing = append(missing, blob)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	id, dir, err := store.StartIngest(ctx)
	if err != nil {
		return fmt.Errorf("starting ingest session: %w", err)
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		// Discard what was written, even if ctx is already canceled, but do
		// not let a daemon that stopped answering hold up the original error.
		// Canceling a session the daemon did commit after all is a no-op: its
		// blobs merely stay unreferenced in the content store.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ingestCleanupTimeout)
		defer cancel()
		if cerr := store.CancelIngest(cleanupCtx, id); cerr != nil {
			err = errors.Join(err, fmt.Errorf("discarding ingest session %s: %w", id, cerr))
		}
	}()

	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(workers)
	for _, blob := range missing {
		g.Go(func() error {
			return writeIngestBlob(gctx, dir, blob)
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if _, err := store.CompleteIngest(ctx, id); err != nil {
		return fmt.Errorf("completing ingest session: %w", err)
	}
	committed = true
	// Report blobs as loaded only now that the content store holds them.
	for _, blob := range missing {
		digest, _, _ := blobDigestAndSize(blob)
		progress.Transferred(ctx, digest.String())
	}
	return nil
}

func blobDigestAndSize(blob blobWorkItem) (ocidigest.Digest, int64, error) {
	h, err := blob.layer.Digest()
	if err != nil {
		return "", 0, fmt.Errorf("getting blob digest: %w", err)
	}
	size, err := blob.layer.Size()
	if err != nil {
		return "", 0, fmt.Errorf("getting size of blob %s: %w", h, err)
	}
	return ocidigest.Digest(h.String()), size, nil
}

// writeIngestBlob writes a blob into an ingest directory, named by its hex
// digest as the content store expects, verifying size and digest on the way:
// the daemon moves ingested files into its store without checking them.
func writeIngestBlob(ctx context.Context, dir string, blob blobWorkItem) error {
	digest, size, err := blobDigestAndSize(blob)
	if err != nil {
		return err
	}
	if digest.Algorithm() != ocidigest.SHA256 {
		return fmt.Errorf("blob %s: the container daemon only stores sha256 blobs", digest)
	}
	if err := digest.Validate(); err != nil {
		return fmt.Errorf("blob %s: %w", digest, err)
	}

	rc, err := blob.layer.Compressed()
	if err != nil {
		return fmt.Errorf("opening blob %s: %w", digest, err)
	}
	defer rc.Close()

	f, err := os.OpenFile(filepath.Join(dir, digest.Encoded()), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("creating blob %s in ingest session: %w", digest, err)
	}
	err = stageBlob(ctx, f, rc, digest, size)
	if cerr := f.Close(); cerr != nil && err == nil {
		err = fmt.Errorf("writing blob %s: %w", digest, cerr)
	}
	return err
}

// stageBlob copies a blob into its ingest file, verifying size and digest.
func stageBlob(ctx context.Context, f io.Writer, rc io.Reader, digest ocidigest.Digest, size int64) error {
	pw, err := progress.PendingWriter(ctx, size, digest.String())
	if err != nil {
		return fmt.Errorf("creating progress bar: %w", err)
	}
	hasher := sha256.New()
	n, err := io.CopyBuffer(io.MultiWriter(f, hasher, pw), rc, make([]byte, ingestCopyBufferSize))
	if err != nil {
		return fmt.Errorf("writing blob %s: %w", digest, err)
	}
	if n != size {
		return fmt.Errorf("blob %s: wrote %d bytes, expected %d", digest, n, size)
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != digest.Encoded() {
		return fmt.Errorf("blob %s: content has digest sha256:%s", digest, got)
	}
	return nil
}

// declareBlobTrackers pre-declares a progress tracker per blob, in order.
func declareBlobTrackers(ctx context.Context, blobs []blobWorkItem) (context.Context, error) {
	names := make([]string, len(blobs))
	sizes := make([]int64, len(blobs))
	for i, blob := range blobs {
		digest, size, err := blobDigestAndSize(blob)
		if err != nil {
			return ctx, err
		}
		names[i] = digest.String()
		sizes[i] = size
	}
	return progress.DeclareTrackers(ctx, names, sizes), nil
}
