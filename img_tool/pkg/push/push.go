package push

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"

	"golang.org/x/sync/errgroup"

	"github.com/google/go-containerregistry/pkg/name"
	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/progress"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/proto/blobcache"
	blobcache_proto "github.com/bazel-contrib/rules_img/img_tool/pkg/proto/blobcache"
	remoteexecution_proto "github.com/bazel-contrib/rules_img/img_tool/pkg/proto/remote-apis/build/bazel/remote/execution/v2"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/referrers"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

type builder struct {
	blobcacheClient    blobcache.BlobsClient
	vfs                VFS
	vfsForOperation    func(api.IndexedPushDeployOperation) VFS
	pusher             *remote.Pusher
	overrideRegistry   string
	overrideRepository string
	extraTags          []string
	remoteOptions      []remote.Option
	referrerOptions    *referrers.Options
	jobs               int
}

func NewBuilder(vfs VFS) *builder {
	return &builder{vfs: vfs, jobs: registryopts.DefaultJobs}
}

func (b *builder) WithBlobcacheClient(client blobcache.BlobsClient) *builder {
	b.blobcacheClient = client
	return b
}

// WithVFSForOperation installs a resolver that picks the VFS an operation's blobs
// are served from, overriding the one passed to NewBuilder for that operation.
//
// It exists for the deduplicated push, which serves the layers of the operations
// that opted in as mount-only layers and the rest as ordinary uploadable ones. That
// distinction is per operation, so it cannot be expressed by a single VFS -- and it
// must not leak: handing a mount-only layer to an operation that did not opt in
// would fail its push on any registry that does not cross-mount blobs.
func (b *builder) WithVFSForOperation(resolve func(api.IndexedPushDeployOperation) VFS) *builder {
	b.vfsForOperation = resolve
	return b
}

func (b *builder) WithPusher(p *remote.Pusher) *builder {
	b.pusher = p
	return b
}

func (b *builder) WithOverrideRegistry(registry string) *builder {
	b.overrideRegistry = registry
	return b
}

func (b *builder) WithOverrideRepository(repository string) *builder {
	b.overrideRepository = repository
	return b
}

func (b *builder) WithExtraTags(tags []string) *builder {
	b.extraTags = tags
	return b
}

func (b *builder) WithRemoteOptions(opts ...remote.Option) *builder {
	b.remoteOptions = opts
	return b
}

// WithReferrerOptions pushes referrers with a referrers.Writer that accesses
// the registry with options, rather than with go-containerregistry's pusher
// alone, so that the referrers tag of a subject keeps every referrer pushed to
// it. The options should use the same transport and credentials as the remote
// options.
func (b *builder) WithReferrerOptions(options referrers.Options) *builder {
	b.referrerOptions = &options
	return b
}

func (b *builder) WithJobs(jobs int) *builder {
	if jobs > 0 {
		b.jobs = jobs
	}
	return b
}

func (b *builder) Build() *uploader {
	return &uploader{
		blobcacheClient:    b.blobcacheClient,
		vfs:                b.vfs,
		vfsForOperation:    b.vfsForOperation,
		pusher:             b.pusher,
		overrideRegistry:   b.overrideRegistry,
		overrideRepository: b.overrideRepository,
		extraTags:          b.extraTags,
		remoteOptions:      b.remoteOptions,
		referrerOptions:    b.referrerOptions,
		jobs:               b.jobs,
	}
}

type uploader struct {
	blobcacheClient    blobcache.BlobsClient
	vfs                VFS
	vfsForOperation    func(api.IndexedPushDeployOperation) VFS
	pusher             *remote.Pusher
	overrideRegistry   string
	overrideRepository string
	extraTags          []string
	remoteOptions      []remote.Option
	referrerOptions    *referrers.Options
	jobs               int
}

// PushedReference is one reference PushAll made a manifest available under.
// Callers use it to tell the references apart when reporting what a deploy
// produced: a tag from a digest, and an image pushed in its own right from an
// attachment.
type PushedReference struct {
	// Ref is the display name using the configured registry spelling.
	// Docker-style parsers may treat a single-label host as a namespace.
	Ref string
	// Tag reports whether Ref names a tag rather than a digest.
	Tag bool
	// Referrer reports whether the pushed manifest is an attachment (an OCI
	// referrer) of another manifest rather than an image in its own right.
	Referrer bool
}

func (u *uploader) PushAll(ctx context.Context, ops []api.IndexedPushDeployOperation, strategy string) (pushed []PushedReference, retErr error) {
	if strategy == "bes" {
		return nil, nil // nothing to do
	}
	if err := u.strategyPreHooks(ctx, ops, strategy); err != nil {
		return nil, err
	}

	type pushItem struct {
		ref      name.Reference
		taggable remote.Taggable
		referrer bool
		digest   string
		task     *progress.Task
		// blobs and sizes are the blobs of the manifest (of every manifest of an
		// index), which pace the item's progress bar.
		blobs []string
		sizes []int64
	}
	var items []pushItem
	var allRefs []PushedReference

	// blobs tracks the progress of every blob upload by repository, so that each
	// item gets a byte bar of its own (it is nil unless progress bars are shown).
	blobs := progress.NewBlobs()

	// collect all operations
	for _, op := range ops {
		digest, err := registryv1.NewHash(op.Root.Digest)
		if err != nil {
			return nil, err
		}
		refs, err := u.tags(op)
		if err != nil {
			return nil, err
		}
		var repository string
		if len(refs) > 0 {
			repository = registryopts.BlobRepository(refs[0].Context())
		}
		taggable, blobDigests, blobSizes, err := u.observedTaggable(op, digest, blobs, repository)
		if err != nil {
			return nil, err
		}
		// A manifest put by tag is also stored under its digest, so with tags the
		// put by digest is redundant: one more manifest write per operation.
		tagged := len(refs) > 1
		// Report the configured spelling. The typed reference may canonicalize
		// docker.io/app to index.docker.io/library/app for registry I/O.
		host, path := u.destination(op)
		baseRef := registryopts.DisplayRepository(host, path)
		for _, ref := range refs {
			_, isTag := ref.(name.Tag)
			sep := "@"
			if isTag {
				sep = ":"
			}
			display := baseRef + sep + ref.Identifier()
			allRefs = append(allRefs, PushedReference{Ref: display, Tag: isTag, Referrer: op.Referrer})
			if tagged && !isTag {
				continue
			}
			items = append(items, pushItem{ref: ref, taggable: taggable, referrer: op.Referrer, digest: digest.String(), blobs: blobDigests, sizes: blobSizes})
		}
	}

	pusher := u.pusher
	if pusher == nil {
		// The progress context carries the live region the items are shown in;
		// their bytes are fed by the update channel below. The push's own context
		// is left alone.
		progressCtx, progCh, finishProgress := progress.TrackTransfers(ctx, "pushed", "pushing")
		// Every item is declared upfront, so that the count of the live region is
		// complete from the start and items waiting for a job show as queued.
		for i := range items {
			noun := "image"
			if items[i].referrer {
				noun = "referrer"
			}
			items[i].task = progress.NewTask(progressCtx, progressLabel(items[i].ref), noun)
			items[i].task.SetArtifact(progress.ShortDigest(items[i].digest))
			items[i].task.TrackBlobs(blobs, registryopts.BlobRepository(items[i].ref.Context()), items[i].blobs, items[i].sizes)
		}
		var err error
		pusher, err = remote.NewPusher(append(u.remoteOptions, remote.WithJobs(u.jobs), remote.WithProgress(progCh))...)
		if err != nil {
			finishProgress(err)
			return nil, fmt.Errorf("creating pusher: %w", err)
		}
		defer func() { finishProgress(retErr) }()
	}

	// Referrers go through a referrers.Writer, which adds them to the
	// referrers tag of their subject on registries without the referrers API
	// (even if the registry already has the manifest), with conditional writes.
	// Without one, go-containerregistry's pusher reads, extends and writes back
	// the tag unconditionally.
	pushReferrer := pusher.Push
	if u.referrerOptions != nil {
		pushReferrer = referrers.NewWriter(pusher, *u.referrerOptions).WithJobs(u.jobs).Push
	}

	// Images first, all at once. Then their referrers, those of one subject in
	// one repository one after another (different subjects, or repositories, in
	// parallel): adding two referrers to the referrers tag of a subject at once
	// conflicts, which the Writer resolves by retrying, and go-containerregistry
	// by losing one of them.
	var images []pushItem
	var referrerGroups [][]pushItem
	groupOf := map[string]int{}
	for _, item := range items {
		if !item.referrer {
			images = append(images, item)
			continue
		}
		subject := subjectOf(item.taggable)
		key := item.ref.Context().Name() + "@" + subject
		i, ok := groupOf[key]
		if !ok || subject == "" {
			i = len(referrerGroups)
			referrerGroups = append(referrerGroups, nil)
			if subject != "" {
				groupOf[key] = i
			}
		}
		referrerGroups[i] = append(referrerGroups[i], item)
	}

	// The registry transport reports the blobs found in the registry, which need
	// no upload, through the context of the requests made for the push.
	if blobs != nil {
		ctx = registryopts.WithBlobObserver(ctx, blobs)
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(u.jobs)
	for _, item := range images {
		g.Go(func() error {
			item.task.Start("pushing")
			err := pusher.Push(gctx, item.ref, item.taggable)
			item.task.Done(err)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(u.jobs)
	for _, group := range referrerGroups {
		g.Go(func() error {
			for _, item := range group {
				item.task.Start("pushing referrer")
				err := pushReferrer(gctx, item.ref, item.taggable)
				item.task.Done(err)
				if err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	return allRefs, nil
}

// observedVFS is implemented by a VFS (deployvfs.VFS) whose layers can report
// the bytes read from them.
type observedVFS interface {
	ObservedTaggable(digest registryv1.Hash, observe func(digest string) func(n int64)) (remote.Taggable, error)
}

// observedTaggable returns the taggable of the operation's manifest. When blobs
// tracks uploads and the operation's VFS supports it, the taggable's layers
// report their reads to blobs for repository, and the blobs of the manifest are
// returned with their sizes, to pace the operation's progress bar.
func (u *uploader) observedTaggable(op api.IndexedPushDeployOperation, digest registryv1.Hash, blobs *progress.Blobs, repository string) (remote.Taggable, []string, []int64, error) {
	vfs := u.vfsFor(op)
	observed, ok := vfs.(observedVFS)
	if blobs == nil || !ok {
		taggable, err := vfs.Taggable(digest)
		return taggable, nil, nil, err
	}
	taggable, err := observed.ObservedTaggable(digest, blobs.ReadObserver(repository))
	if err != nil {
		return nil, nil, nil, err
	}
	// Use the descriptors that populated the VFS. Walking it again just for
	// progress would reopen every manifest and config, even on a lazy push.
	// Keep each child's blob list for the case where a manifest HEAD lets
	// the pusher skip it without checking any of its blobs.
	var digests []string
	var sizes []int64
	for _, manifest := range op.Manifests {
		start := len(digests)
		digests = append(digests, manifest.Config.Digest)
		sizes = append(sizes, manifest.Config.Size)
		for _, layer := range manifest.LayerBlobs {
			digests = append(digests, layer.Digest)
			sizes = append(sizes, layer.Size)
		}
		blobs.TrackManifest(repository, manifest.Descriptor.Digest, digests[start:])
	}
	return taggable, digests, sizes, nil
}

// progressLabel names a pushed reference in the live region: a tag as it is, a
// digest shortened like the live region shortens blob digests, as the full one
// would take up the whole row.
func progressLabel(ref name.Reference) string {
	if digest, ok := ref.(name.Digest); ok {
		return digest.Context().String() + "@" + progress.ShortDigest(digest.DigestStr())
	}
	return ref.String()
}

// subjectOf returns the digest of a manifest's subject, or "" if it has none
// (or can't be read, which the push itself will then report).
func subjectOf(taggable remote.Taggable) string {
	raw, err := taggable.RawManifest()
	if err != nil {
		return ""
	}
	var manifest struct {
		Subject *struct {
			Digest string `json:"digest"`
		} `json:"subject"`
	}
	if json.Unmarshal(raw, &manifest) != nil || manifest.Subject == nil {
		return ""
	}
	return manifest.Subject.Digest
}

// vfsFor returns the VFS an operation's blobs are served from: the per-operation
// one when a resolver is installed (see WithVFSForOperation), else the uploader's.
func (u *uploader) vfsFor(op api.IndexedPushDeployOperation) VFS {
	if u.vfsForOperation == nil {
		return u.vfs
	}
	if resolved := u.vfsForOperation(op); resolved != nil {
		return resolved
	}
	return u.vfs
}

func (u *uploader) destination(op api.IndexedPushDeployOperation) (string, string) {
	return cmp.Or(u.overrideRegistry, op.Registry), cmp.Or(u.overrideRepository, op.Repository)
}

// tags returns the digest and tag references used for registry I/O.
func (u *uploader) tags(op api.IndexedPushDeployOperation) ([]name.Reference, error) {
	registry, repository := u.destination(op)
	// The digest comes first, followed by the operation and extra tags.
	digestRef, err := registryopts.NewDigest(registry, repository, op.Root.Digest)
	if err != nil {
		return nil, err
	}
	refs := []name.Reference{digestRef}

	// Extra tags name the image, not its referrers: a referrer only gets the
	// tags of its own operation (such as cosign's legacy tags).
	allTags := slices.Clone(op.Tags)
	if !op.Referrer {
		allTags = append(allTags, u.extraTags...)
	}
	allTags = deduplicateAndSort(allTags)
	for _, tag := range allTags {
		tagRef, err := registryopts.NewTag(registry, repository, tag)
		if err != nil {
			return nil, err
		}
		refs = append(refs, tagRef)
	}
	return refs, nil
}

func (u *uploader) strategyPreHooks(ctx context.Context, ops []api.IndexedPushDeployOperation, strategy string) error {
	switch strategy {
	case "cas_registry":
		return u.casRegistryPreHook(ctx, ops)
	}
	return nil
}

func (u *uploader) casRegistryPreHook(ctx context.Context, ops []api.IndexedPushDeployOperation) error {
	if u.blobcacheClient == nil {
		return errors.New("blobcache client is required for cas_registry push strategy")
	}

	blobs, err := u.vfs.Digests()
	if err != nil {
		return fmt.Errorf("getting list of digests from VFS for blobcache: %w", err)
	}
	blobDigests := make([]*remoteexecution_proto.Digest, len(blobs))

	for i, blob := range blobs {
		sz, err := u.vfs.SizeOf(blob)
		if err != nil {
			return fmt.Errorf("getting size of blob %s: %w", blob.String(), err)
		}
		blobDigests[i] = &remoteexecution_proto.Digest{
			Hash:      blob.Hex,
			SizeBytes: sz,
		}
	}
	// TODO: perform optional consistency check here
	// by parsing the response and comparing to the list of blobs
	// we expect to be present in the CAS registry.
	_, err = u.blobcacheClient.Commit(ctx, &blobcache_proto.CommitRequest{
		BlobDigests:    blobDigests,
		DigestFunction: remoteexecution_proto.DigestFunction_SHA256,
	})
	if err != nil {
		return fmt.Errorf("committing blobs to CAS registry: %w", err)
	}
	return nil
}

// VFS is what the uploader needs of a blob source: the taggable graph rooted at a
// manifest digest, and the digests and sizes of the blobs it references.
type VFS interface {
	Taggable(digest registryv1.Hash) (remote.Taggable, error)
	Digests() ([]registryv1.Hash, error)
	SizeOf(digest registryv1.Hash) (int64, error)
}

func deduplicateAndSort(tags []string) []string {
	if len(tags) == 0 {
		return tags
	}
	sort.Strings(tags)
	tags = slices.Compact(tags)
	var outTags []string
	for _, tag := range tags {
		if tag != "" {
			outTags = append(outTags, tag)
		}
	}
	return outTags
}
