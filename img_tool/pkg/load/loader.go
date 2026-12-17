package load

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"time"

	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	ocidigest "github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/containerd"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/docker"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/ocilayout"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/progress"
)

type builder struct {
	vfs                vfs
	platforms          []string
	extraTags          []string
	overrideRegistry   string
	overrideRepository string
}

func NewBuilder(vfs vfs) *builder {
	return &builder{vfs: vfs}
}

func (b *builder) WithPlatforms(platforms []string) *builder {
	b.platforms = platforms
	return b
}

func (b *builder) WithExtraTags(tags []string) *builder {
	b.extraTags = tags
	return b
}

// WithOverrideRegistry sets a deploy-time registry override. It only affects
// operations that already carry a non-empty registry/repository (split mode);
// see loader.imageNames.
func (b *builder) WithOverrideRegistry(registry string) *builder {
	b.overrideRegistry = registry
	return b
}

// WithOverrideRepository sets a deploy-time repository override. It only affects
// operations that already carry a non-empty registry/repository (split mode);
// see loader.imageNames.
func (b *builder) WithOverrideRepository(repository string) *builder {
	b.overrideRepository = repository
	return b
}

func (b *builder) Build() *loader {
	return &loader{
		vfs:                b.vfs,
		platforms:          b.platforms,
		extraTags:          b.extraTags,
		overrideRegistry:   b.overrideRegistry,
		overrideRepository: b.overrideRepository,
	}
}

type loader struct {
	vfs                vfs
	platforms          []string
	extraTags          []string
	overrideRegistry   string
	overrideRepository string
	// connectContainerization overrides how the container daemon is reached
	// (for tests); nil means over XPC.
	connectContainerization func(context.Context) (containerizationStore, error)
}

// imageNames reconstructs the operation's image names, applying the deploy-time
// registry/repository overrides. Overrides take effect only in split mode, i.e.
// when the operation's own registry AND repository are non-empty; when they are
// empty (the rules_oci-compatible fallback) the tags are already full references
// and are returned verbatim without applying any override.
func (l *loader) imageNames(op api.IndexedLoadDeployOperation) []string {
	registry, repository := op.Registry, op.Repository
	if registry != "" && repository != "" {
		if l.overrideRegistry != "" {
			registry = l.overrideRegistry
		}
		if l.overrideRepository != "" {
			repository = l.overrideRepository
		}
	}
	return api.QualifyLoadTags(registry, repository, op.Tags)
}

// tags returns the combined list of full image references for the operation.
// The operation's own tags are reconstructed from registry/repository/tags (see
// imageNames): they are bare tags when a registry/repository is set, and
// already-full references otherwise. Extra tags supplied at runtime via --tag
// are always treated as full references, never reconstructed.
//
// Every reference, the operation's own and the extra ones alike, goes through
// api.NormalizeLoadReference: the names are used as configured, so an
// unparseable one is reported instead of being handed to a daemon that cannot
// resolve it.
func (l *loader) tags(op api.IndexedLoadDeployOperation) ([]string, error) {
	names := l.imageNames(op)
	allTags := make([]string, 0, len(names)+len(l.extraTags))
	allTags = append(allTags, names...)
	allTags = append(allTags, l.extraTags...)
	allTags, err := api.NormalizeLoadReferences(deduplicateAndSort(allTags))
	if err != nil {
		return nil, err
	}
	return deduplicateAndSort(allTags), nil
}

func containerdImageName(daemon, tag string) string {
	if daemon == "docker" {
		return api.DockerStorageName(tag)
	}
	return tag
}

// Docker and explicit containerd operations can share one store. Resolve
// overrides and names before writing anything: updating a single key twice
// would report both images as loaded even though only the last one survived.
func (l *loader) validateContainerdBindings(ops []api.IndexedLoadDeployOperation) error {
	if len(ops) < 2 {
		return nil
	}
	type binding struct{ tag, digest string }
	// Collect Docker claims first, so mixed batches are order-independent
	// without changing how explicit containerd-only updates are handled.
	dockerNames := make(map[string]binding)
	for _, daemon := range []string{"docker", "containerd"} {
		if daemon == "containerd" && len(dockerNames) == 0 {
			break
		}
		for _, op := range ops {
			if op.Daemon != daemon {
				continue
			}
			tags, err := l.tags(op)
			if err != nil {
				return err
			}
			for _, tag := range tags {
				key := containerdImageName(daemon, tag)
				if prev, ok := dockerNames[key]; ok && prev.digest != op.Root.Digest {
					return fmt.Errorf("conflicting containerd name %q: %q (%s) and %q (%s)", key, prev.tag, prev.digest, tag, op.Root.Digest)
				}
				if daemon == "docker" {
					dockerNames[key] = binding{tag, op.Root.Digest}
				}
			}
		}
	}
	return nil
}

func (l *loader) LoadAll(ctx context.Context, ops []api.IndexedLoadDeployOperation) ([]string, error) {
	plan, err := l.Prepare(ctx, ops)
	if err != nil {
		return nil, err
	}
	defer plan.Close()
	return plan.Run(ctx)
}

// PreparedLoad owns the daemon connections and transport choices for one batch.
// Close it even if the deployment stops before Run.
type PreparedLoad struct {
	loader           *loader
	tasks            *taskSet
	client           *containerd.Client
	containerization containerizationStore
}

// Close releases the connections acquired during preparation.
func (p *PreparedLoad) Close() {
	if p.client != nil {
		p.client.Close()
	}
	if p.containerization != nil {
		p.containerization.Close()
	}
	*p = PreparedLoad{}
}

// Prepare chooses the actual transports and validates their names before the
// caller changes any registry or daemon. It does not start a lease or an upload.
func (l *loader) Prepare(ctx context.Context, ops []api.IndexedLoadDeployOperation) (_ *PreparedLoad, err error) {
	ctx = containerd.WithNamespace(ctx, "moby")
	plan := &PreparedLoad{loader: l, tasks: newTaskSet(l.vfs, l.platforms)}
	defer func() {
		if err != nil {
			plan.Close()
		}
	}()

	// Check what daemons we're targeting
	hasContainerd := false
	hasDocker := false
	hasContainerization := false
	for _, op := range ops {
		switch op.Daemon {
		case "containerd":
			hasContainerd = true
		case "docker":
			hasDocker = true
		case "containerization":
			hasContainerization = true
		}
		// Note: podman and generic operations don't need containerd, so we don't track them
	}

	// Load into Apple's container daemon directly when it is reachable, so
	// only the blobs it lacks are transferred.
	if hasContainerization {
		plan.containerization = l.containerizationClient(ctx)
	}

	// Upgrading a docker load to a direct containerd write is only correct when
	// the docker daemon shares this machine's containerd content store, and
	// actually reads its images from it. Otherwise the image would land in a
	// store that daemon never reads.
	upgradeDockerLoads := hasDocker
	if hasDocker {
		if endpoint := docker.EffectiveDaemonHost(ctx); endpoint.Remote {
			upgradeDockerLoads = false
			progress.Fprintf(os.Stderr, "\033[33mNOTE:\033[0m %s points at a non-local Docker daemon (%s).\n", endpoint.Source, endpoint.Host)
			progress.Fprintln(os.Stderr, "Using 'docker load' instead of loading into the local containerd, so the image reaches that daemon.")
		} else if err := containerd.DockerUsesContainerd(ctx); err != nil {
			upgradeDockerLoads = false
			printDockerLoadFallbackWarning("Docker does not read its images from containerd.", err)
		}
	}

	if hasContainerd || upgradeDockerLoads {
		client, connectErr := ConnectToContainerd(ctx)
		if connectErr != nil {
			if upgradeDockerLoads {
				printDockerLoadFallbackWarning("Could not connect to Docker's containerd.", connectErr)
			}
			if hasContainerd {
				return nil, fmt.Errorf("containerd not available for loading images, but containerd daemon requested as load target: %w", connectErr)
			}
		} else {
			plan.client = client
		}
	}

	for _, op := range ops {
		if err := plan.tasks.addOperation(op, plan.client != nil && upgradeDockerLoads); err != nil {
			return nil, fmt.Errorf("adding operation for daemon %s: %w", op.Daemon, err)
		}
	}

	// Direct writes share the containerd queue. Docker CLI streams go to
	// the selected Docker daemon, which may be a different store.
	for _, transport := range []string{"containerd", "docker"} {
		if err := l.validateContainerdBindings(plan.tasks.operations(transport)); err != nil {
			return nil, err
		}
	}

	return plan, nil
}

// Run executes the validated batch once. It uses the same clients and queues
// selected by Prepare, with the caller's cancellation context.
func (p *PreparedLoad) Run(ctx context.Context) ([]string, error) {
	if p.tasks == nil {
		return nil, fmt.Errorf("load plan already executed or closed")
	}
	tasks := p.tasks
	p.tasks = nil
	l := p.loader
	ctx = containerd.WithNamespace(ctx, "moby")
	var pushedTags []string
	for _, daemon := range tasks.daemons() {
		ops := tasks.operations(daemon)
		blobs := tasks.blobs(daemon)

		switch daemon {
		case "containerd":
			client := p.client
			leaseService := client.LeaseService()

			lease, err := leaseService.Create(ctx, map[string]string{
				// max age of the lease
				"containerd.io/gc.expire": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
			})
			if err != nil {
				return nil, fmt.Errorf("creating lease: %w", err)
			}
			defer leaseService.Delete(ctx, lease)

			ctx = containerd.WithLease(ctx, lease)

			// extra scope to ensure progress stops before printing tags
			// otherwise, the "defer" will run too late
			{
				// Setup progress tracking for concurrent blob uploads
				ctx, stopProgress := progress.InitProgress(ctx, "loaded")
				defer stopProgress()

				// Pre-declare all trackers in deterministic order
				ctx, err := declareBlobTrackers(ctx, blobs)
				if err != nil {
					return nil, err
				}

				// Load all blobs in parallel...
				contentStore := client.ContentStore()
				if err := uploadBlobsParallel(ctx, contentStore, blobs, defaultWorkers); err != nil {
					return nil, fmt.Errorf("uploading blobs to containerd: %w", err)
				}
			}

			// ...then all images
			imageService := client.ImageService()
			for _, op := range ops {
				loadedTags, err := l.loadContainerd(ctx, imageService, op)
				if err != nil {
					return nil, fmt.Errorf("loading image via containerd: %w", err)
				}
				pushedTags = append(pushedTags, loadedTags...)
			}
		case "containerization":
			if p.containerization != nil {
				loadedTags, err := l.loadContainerization(ctx, p.containerization, ops, blobs)
				if err != nil {
					return nil, fmt.Errorf("loading images into the container daemon: %w", err)
				}
				pushedTags = append(pushedTags, loadedTags...)
				continue
			}
			// Fall back to `container image load`
			for _, op := range ops {
				loadedTags, err := l.loadViaDockerOrPodman(ctx, op)
				if err != nil {
					return nil, fmt.Errorf("loading image via %s: %w", daemon, err)
				}
				pushedTags = append(pushedTags, loadedTags...)
			}
		case "docker", "podman", "generic":
			// Load all images via docker/podman/generic load
			for _, op := range ops {
				loadedTags, err := l.loadViaDockerOrPodman(ctx, op)
				if err != nil {
					return nil, fmt.Errorf("loading image via %s: %w", daemon, err)
				}
				pushedTags = append(pushedTags, loadedTags...)
			}
		case "tar":
			// Stream unified tar to stdout
			for _, op := range ops {
				loadedTags, err := l.streamToStdout(ctx, op)
				if err != nil {
					return nil, fmt.Errorf("streaming tar to stdout: %w", err)
				}
				pushedTags = append(pushedTags, loadedTags...)
			}
		default:
			return nil, fmt.Errorf("unsupported daemon: %s", daemon)
		}
	}
	return pushedTags, nil
}

// loadContainerd loads an image into containerd
// Assumes blobs are already uploaded
func (l *loader) loadContainerd(ctx context.Context, imageService containerd.ImageService, op api.IndexedLoadDeployOperation) ([]string, error) {
	ctx = containerd.WithNamespace(ctx, "moby")

	ociDigest, err := ocidigest.Parse(op.Root.Digest)
	if err != nil {
		return nil, fmt.Errorf("parsing root digest %s: %w", op.Root.Digest, err)
	}

	target := ocispec.Descriptor{
		MediaType: op.Root.MediaType,
		Digest:    ociDigest,
		Size:      op.Root.Size,
	}

	// Print digest once
	progress.Fprintf(os.Stdout, "%s\n", target.Digest)

	var loadedTags []string
	allTags, err := l.tags(op)
	if err != nil {
		return nil, err
	}
	for _, tag := range allTags {
		img := containerd.Image{
			Name:   containerdImageName(op.Daemon, tag),
			Target: target,
		}
		_, err = imageService.Create(ctx, img)
		if err != nil && containerd.IsAlreadyExists(err) {
			_, err = imageService.Update(ctx, img)
		}
		if err != nil {
			return nil, fmt.Errorf("creating/updating image: %w", err)
		}

		// Print tag without digest
		progress.Fprintf(os.Stdout, "%s\n", tag)
		loadedTags = append(loadedTags, tag)
	}

	return loadedTags, nil
}

func (l *loader) loadViaDockerOrPodman(ctx context.Context, op api.IndexedLoadDeployOperation) ([]string, error) {
	// The loader inherits stdout and stderr. Its output would move the
	// cursor underneath any concurrent push's live region.
	resume := progress.Suspend()
	defer resume()

	// Create a pipe to stream the tar to docker/podman load
	pr, pw := io.Pipe()

	// Start docker/podman load in the background
	errCh := make(chan error, 1)
	go func() {
		err := docker.LoadWithDaemon(pr, op.Daemon)
		pr.Close()
		errCh <- err
	}()

	// Stream the tar to the pipe writer
	loadedTags, err := l.streamDockerTar(ctx, op, pw)
	pw.Close() // Always close, even on error

	// Wait for docker/podman load to complete
	loadErr := <-errCh

	// Return the first error
	if err != nil {
		return nil, fmt.Errorf("streaming tar to %s load: stream error: %w, load error: %w", op.Daemon, err, loadErr)
	}
	if loadErr != nil {
		return nil, loadErr
	}
	return loadedTags, nil
}

func (l *loader) streamDockerTar(ctx context.Context, op api.IndexedLoadDeployOperation, w io.Writer) ([]string, error) {
	tags, err := l.tags(op)
	if err != nil {
		return nil, err
	}

	// Podman, generic and Apple loaders also use this archive format but
	// do not opt in to Docker's containerd storage convention.
	format := ocilayout.DockerSave().WithDockerStorageNames(op.Daemon == "docker" || op.Daemon == "tar")
	blobSource := &vfsBlobSource{vfs: l.vfs}
	progressFn := func(ctx context.Context, size int64, name string) io.Writer {
		pw, err := progress.Writer(ctx, size, name)
		if err != nil {
			return nil
		}
		return pw
	}

	if op.RootKind == "index" {
		indexDigest, err := registryv1.NewHash(op.Root.Digest)
		if err != nil {
			return nil, err
		}
		index, err := l.vfs.ImageIndex(indexDigest)
		if err != nil {
			return nil, err
		}
		rawIndex, err := index.RawManifest()
		if err != nil {
			return nil, err
		}
		indexManifest, err := index.IndexManifest()
		if err != nil {
			return nil, err
		}

		b := ocilayout.New(format.WithIndexStyle(ocilayout.IndexWrapping)).
			WithTags(tags).
			WithOCITags(tags).
			WithProgress(progressFn).
			WithManifestFilter(l.makeManifestFilter()).
			SetRootIndex(ocilayout.BlobFromBytes(rawIndex))

		for _, desc := range indexManifest.Manifests {
			img, err := l.vfs.Image(desc.Digest)
			if err != nil {
				return nil, fmt.Errorf("getting image for %s: %w", desc.Digest, err)
			}
			rawManifest, err := img.RawManifest()
			if err != nil {
				return nil, fmt.Errorf("getting raw manifest for %s: %w", desc.Digest, err)
			}
			manifest, err := img.Manifest()
			if err != nil {
				return nil, fmt.Errorf("getting manifest for %s: %w", desc.Digest, err)
			}
			b.AddManifest(ocilayout.ManifestInputFromVFS(blobSource, manifest, rawManifest, desc.Platform))
		}

		if err := b.WriteToWriter(ctx, w); err != nil {
			return nil, err
		}
		return tags, nil
	} else if op.RootKind == "manifest" && len(op.Manifests) == 1 {
		digest, err := registryv1.NewHash(op.Manifests[0].Descriptor.Digest)
		if err != nil {
			return nil, err
		}
		if err := l.validateManifestPlatform(digest); err != nil {
			return nil, fmt.Errorf("single manifest validation failed: %w", err)
		}
		img, err := l.vfs.Image(digest)
		if err != nil {
			return nil, err
		}
		rawManifest, err := img.RawManifest()
		if err != nil {
			return nil, err
		}
		manifest, err := img.Manifest()
		if err != nil {
			return nil, err
		}
		b := ocilayout.New(format).
			WithTags(tags).
			WithOCITags(tags).
			WithProgress(progressFn).
			AddManifest(ocilayout.ManifestInputFromVFS(blobSource, manifest, rawManifest, nil))
		if err := b.WriteToWriter(ctx, w); err != nil {
			return nil, err
		}
		return tags, nil
	}

	return nil, fmt.Errorf("no manifest or index provided")
}

func (l *loader) makeManifestFilter() ocilayout.ManifestFilter {
	platforms := l.platforms
	return func(manifests []ocilayout.ManifestDescriptor) ([]int, int) {
		if len(manifests) == 0 {
			return nil, 0
		}

		// If "all" is specified or no platform filter, include all
		if contains(platforms, "all") || len(platforms) == 0 {
			included := make([]int, len(manifests))
			for i := range manifests {
				included[i] = i
			}
			// Default: best match for current platform
			defaultPlatforms := []string{getCurrentPlatform()}
			defaultIdx := 0
			for i, m := range manifests {
				if m.Platform != nil && platformMatches(m.Platform, defaultPlatforms) {
					defaultIdx = i
					break
				}
			}
			return included, defaultIdx
		}

		// Filter to matching platforms
		var included []int
		for i, m := range manifests {
			if m.Platform != nil && platformMatches(m.Platform, platforms) {
				included = append(included, i)
			}
		}
		if len(included) == 0 {
			included = []int{0}
		}
		return included, included[0]
	}
}

func (l *loader) streamToStdout(ctx context.Context, op api.IndexedLoadDeployOperation) ([]string, error) {
	tags, err := l.streamDockerTar(ctx, op, os.Stdout)
	if err != nil {
		return nil, err
	}
	// Print tags to stderr (stdout has the tar)
	for _, tag := range tags {
		progress.Fprintln(os.Stderr, tag)
	}
	return tags, nil
}

// printDockerLoadFallbackWarning explains why the direct containerd path is
// unavailable and what falling back to `docker load` costs.
func printDockerLoadFallbackWarning(headline string, cause error) {
	progress.Fprintf(os.Stderr, "\n\033[33mWARNING: %s\033[0m\n", headline)
	if cause != nil {
		progress.Fprintf(os.Stderr, "%v\n", cause)
	}
	progress.Fprintln(os.Stderr, "This will use 'docker load' which is significantly slower than direct containerd loading.")
	progress.Fprintln(os.Stderr, "")
	progress.Fprintln(os.Stderr, "\033[33mIMPORTANT: The digest of the image will be different due to the use of 'docker load'.\033[0m")
	progress.Fprintln(os.Stderr, "Docker load creates a custom Docker manifest that doesn't adhere to OCI spec.")
	progress.Fprintln(os.Stderr, "If you can load into the containerd backend, you can load the exact OCI image with the expected digest.")
	progress.Fprintln(os.Stderr, "See: https://github.com/bazel-contrib/rules_img/issues/76")
	progress.Fprintln(os.Stderr, "")
	if runtime.GOOS == "darwin" {
		progress.Fprintln(os.Stderr, "\033[33mmacOS note:\033[0m On macOS, containerd runs in a Linux VM, so the containerd socket")
		progress.Fprintln(os.Stderr, "is never accessible from the host. Docker is working on exposing the content store")
		progress.Fprintln(os.Stderr, "via the docker socket, which will soon make incremental loading available via the docker socket.")
		progress.Fprintln(os.Stderr, "")
	} else {
		progress.Fprintln(os.Stderr, "If Docker is not configured to read its images from containerd, see:")
		progress.Fprintln(os.Stderr, "  https://docs.docker.com/storage/containerd/")
		progress.Fprintln(os.Stderr, "")
	}
}

type taskSet struct {
	vfs                 vfs
	platforms           []string
	blobsForDaemon      map[string]map[string]blobWorkItem
	operationsForDaemon map[string][]api.IndexedLoadDeployOperation
}

func newTaskSet(vfs vfs, platforms []string) *taskSet {
	ts := &taskSet{
		vfs:                 vfs,
		platforms:           platforms,
		blobsForDaemon:      map[string]map[string]blobWorkItem{},
		operationsForDaemon: make(map[string][]api.IndexedLoadDeployOperation),
	}
	return ts
}

func (ts *taskSet) addOperation(op api.IndexedLoadDeployOperation, upgradeDocker bool) error {
	// Group transfers by transport, but keep the requested daemon on each
	// operation: only Docker needs qualified containerd storage names.
	transport := op.Daemon
	if upgradeDocker && transport == "docker" {
		transport = "containerd"
	}
	ts.operationsForDaemon[transport] = append(ts.operationsForDaemon[transport], op)
	if _, exists := ts.blobsForDaemon[transport]; !exists {
		ts.blobsForDaemon[transport] = make(map[string]blobWorkItem)
	}
	workItems, err := ts.collectBlobs(op)
	if err != nil {
		return fmt.Errorf("collecting blobs for operation: %w", err)
	}
	for _, item := range workItems {
		digest, err := item.layer.Digest()
		if err != nil {
			return fmt.Errorf("getting digest of blob: %w", err)
		}
		ts.blobsForDaemon[transport][digest.String()] = item
	}
	return nil
}

func (ts *taskSet) daemons() []string {
	daemons := make([]string, 0, len(ts.operationsForDaemon))
	for daemon := range ts.operationsForDaemon {
		daemons = append(daemons, daemon)
	}
	slices.Sort(daemons)
	return daemons
}

func (ts *taskSet) operations(daemon string) []api.IndexedLoadDeployOperation {
	return ts.operationsForDaemon[daemon]
}

func (ts *taskSet) blobs(daemon string) []blobWorkItem {
	blobMap, exists := ts.blobsForDaemon[daemon]
	if !exists {
		return nil
	}
	blobs := make([]blobWorkItem, 0, len(blobMap))
	for _, item := range blobMap {
		blobs = append(blobs, item)
	}
	return blobs
}

func (ts *taskSet) collectBlobs(op api.IndexedLoadDeployOperation) ([]blobWorkItem, error) {
	digest, err := registryv1.NewHash(op.Root.Digest)
	if err != nil {
		return nil, err
	}

	if op.RootKind == "index" {
		// `container image load` loads every platform of an index unless
		// told otherwise, and the container daemon can run other platforms
		// (amd64 under Rosetta); keep that default for direct loads into it.
		allByDefault := op.Daemon == "containerization" && len(ts.platforms) == 0
		return ts.collectBlobsForIndex(digest, allByDefault)
	} else if op.RootKind == "manifest" {
		// Validate that the single manifest matches requested platform if explicit
		if err := ts.validateManifestPlatform(digest); err != nil {
			return nil, fmt.Errorf("single manifest validation failed: %w", err)
		}
		return ts.collectBlobsForManifest(digest)
	}
	return nil, fmt.Errorf("unsupported root kind: %s", op.RootKind)
}

// collectBlobsForIndex collects the blobs of the index's selected platforms.
// Without a platform filter it selects the current platform, or every
// platform if allByDefault is set.
func (ts *taskSet) collectBlobsForIndex(indexDigest registryv1.Hash, allByDefault bool) ([]blobWorkItem, error) {
	index, err := ts.vfs.ImageIndex(indexDigest)
	if err != nil {
		return nil, fmt.Errorf("getting image for root %s: %w", indexDigest, err)
	}
	indexManifest, err := index.IndexManifest()
	if err != nil {
		return nil, fmt.Errorf("getting index manifest for root %s: %w", indexDigest, err)
	}

	// Determine which platforms to load
	platforms := ts.platforms
	loadAllPlatforms := allByDefault || ts.shouldLoadAllPlatforms()

	// If not loading all platforms and no platforms specified, select default
	if !loadAllPlatforms && len(platforms) == 0 {
		// If only one manifest, use it
		if len(indexManifest.Manifests) == 1 {
			platforms = nil // Will match the single manifest
		} else {
			// Use current platform
			platforms = []string{getCurrentPlatform()}
		}
	}

	var allBlobs []blobWorkItem
	indexLabels := make(map[string]string)
	labelIndex := 0
	matchedAny := false
	for _, manifestDesc := range indexManifest.Manifests {
		// Skip manifests that don't match the platform filter (unless loading all)
		if !loadAllPlatforms && !platformMatches(manifestDesc.Platform, platforms) {
			continue
		}

		matchedAny = true
		blobs, err := ts.collectBlobsForManifest(manifestDesc.Digest)
		if err != nil {
			return nil, err
		}
		allBlobs = append(allBlobs, blobs...)
		indexLabels[fmt.Sprintf("containerd.io/gc.ref.content.m.%d", labelIndex)] = manifestDesc.Digest.String()
		labelIndex++
	}

	// If explicit platforms were requested but none matched, fail
	if ts.hasExplicitPlatforms() && !matchedAny {
		return nil, fmt.Errorf("no manifest found matching requested platform(s): %v", ts.platforms)
	}

	// Add the index itself as a blob to upload
	indexLayer, err := ts.vfs.ManifestBlob(indexDigest)
	if err != nil {
		return nil, fmt.Errorf("getting manifest blob for %s: %w", indexDigest.String(), err)
	}

	allBlobs = append(allBlobs, blobWorkItem{
		layer:  indexLayer,
		labels: indexLabels,
	})

	return allBlobs, nil
}

// shouldLoadAllPlatforms returns true if the "all" sentinel value is present in platforms
func (ts *taskSet) shouldLoadAllPlatforms() bool {
	return contains(ts.platforms, "all")
}

// hasExplicitPlatforms returns true if the user explicitly specified platform(s) (excluding "all")
func (ts *taskSet) hasExplicitPlatforms() bool {
	if len(ts.platforms) == 0 {
		return false
	}
	// If only "all" is specified, it's not explicit platform selection
	if len(ts.platforms) == 1 && ts.platforms[0] == "all" {
		return false
	}
	return true
}

// validateManifestPlatform checks if a manifest's platform matches the requested platforms
// Returns an error if explicit platforms were requested but don't match
func (ts *taskSet) validateManifestPlatform(digest registryv1.Hash) error {
	if !ts.hasExplicitPlatforms() {
		return nil // No explicit platforms requested, any platform is OK
	}

	img, err := ts.vfs.Image(digest)
	if err != nil {
		return fmt.Errorf("getting image for validation: %w", err)
	}

	configFile, err := img.ConfigFile()
	if err != nil {
		return fmt.Errorf("getting config file for validation: %w", err)
	}

	manifestPlatform := registryv1.Platform{
		OS:           configFile.OS,
		Architecture: configFile.Architecture,
		Variant:      configFile.Variant,
	}

	if !platformMatches(&manifestPlatform, ts.platforms) {
		return fmt.Errorf("image platform %s/%s does not match requested platform(s): %v",
			manifestPlatform.OS, manifestPlatform.Architecture, ts.platforms)
	}

	return nil
}

// validateManifestPlatform checks if a manifest's platform matches the requested platforms
// Returns an error if explicit platforms were requested but don't match
func (l *loader) validateManifestPlatform(digest registryv1.Hash) error {
	if !l.hasExplicitPlatforms() {
		return nil // No explicit platforms requested, any platform is OK
	}

	img, err := l.vfs.Image(digest)
	if err != nil {
		return fmt.Errorf("getting image for validation: %w", err)
	}

	configFile, err := img.ConfigFile()
	if err != nil {
		return fmt.Errorf("getting config file for validation: %w", err)
	}

	manifestPlatform := registryv1.Platform{
		OS:           configFile.OS,
		Architecture: configFile.Architecture,
		Variant:      configFile.Variant,
	}

	if !platformMatches(&manifestPlatform, l.platforms) {
		return fmt.Errorf("image platform %s/%s does not match requested platform(s): %v",
			manifestPlatform.OS, manifestPlatform.Architecture, l.platforms)
	}

	return nil
}

// hasExplicitPlatforms returns true if the user explicitly specified platform(s) (excluding "all")
func (l *loader) hasExplicitPlatforms() bool {
	if len(l.platforms) == 0 {
		return false
	}
	// If only "all" is specified, it's not explicit platform selection
	if len(l.platforms) == 1 && l.platforms[0] == "all" {
		return false
	}
	return true
}

func (ts *taskSet) collectBlobsForManifest(imageDigest registryv1.Hash) ([]blobWorkItem, error) {
	image, err := ts.vfs.Image(imageDigest)
	if err != nil {
		return nil, fmt.Errorf("getting image for root %s: %w", imageDigest, err)
	}
	imageManifest, err := image.Manifest()
	if err != nil {
		return nil, fmt.Errorf("getting image manifest for root %s: %w", imageDigest, err)
	}

	var blobs []blobWorkItem
	handleLayer := func(entry registryv1.Descriptor) error {
		layer, err := ts.vfs.Layer(entry.Digest)
		if err != nil {
			return fmt.Errorf("getting layer %s: %w", entry.Digest.String(), err)
		}
		blobs = append(blobs, blobWorkItem{
			layer: layer,
		})
		return nil
	}

	if err := handleLayer(imageManifest.Config); err != nil {
		return nil, err
	}

	for _, entry := range imageManifest.Layers {
		if err := handleLayer(entry); err != nil {
			return nil, err
		}
	}

	// Add the manifest itself as a blob to upload
	manifestLayer, err := ts.vfs.ManifestBlob(imageDigest)
	if err != nil {
		return nil, fmt.Errorf("getting manifest blob for %s: %w", imageDigest.String(), err)
	}
	blobs = append(blobs, blobWorkItem{
		layer:  manifestLayer,
		labels: computeManifestGCLabels(imageManifest),
	})

	return blobs, nil
}

type vfs interface {
	ImageIndex(digest registryv1.Hash) (registryv1.ImageIndex, error)
	Image(digest registryv1.Hash) (registryv1.Image, error)
	Layer(digest registryv1.Hash) (registryv1.Layer, error)
	ManifestBlob(digest registryv1.Hash) (registryv1.Layer, error)
	DigestsFromRoot(root registryv1.Hash) ([]registryv1.Hash, error)
	SizeOf(digest registryv1.Hash) (int64, error)
}

// deduplicateAndSort removes duplicates and sorts a slice of strings
func deduplicateAndSort(tags []string) []string {
	if len(tags) == 0 {
		return tags
	}

	// Sort first, then compact to remove consecutive duplicates
	slices.Sort(tags)
	tags = slices.Compact(tags)

	// Remove empty tags
	var outTags []string
	for _, tag := range tags {
		if tag != "" {
			outTags = append(outTags, tag)
		}
	}
	return outTags
}

type vfsBlobSource struct {
	vfs vfs
}

func (v *vfsBlobSource) OpenBlob(ctx context.Context, hexDigest string) (io.ReadCloser, int64, error) {
	hash := registryv1.Hash{Algorithm: "sha256", Hex: hexDigest}
	layer, err := v.vfs.Layer(hash)
	if err != nil {
		layer, err = v.vfs.ManifestBlob(hash)
		if err != nil {
			return nil, 0, fmt.Errorf("blob %s not found in VFS", hexDigest)
		}
	}
	size, err := layer.Size()
	if err != nil {
		return nil, 0, fmt.Errorf("getting size for blob %s: %w", hexDigest, err)
	}
	rc, err := layer.Compressed()
	if err != nil {
		return nil, 0, fmt.Errorf("opening blob %s: %w", hexDigest, err)
	}
	return rc, size, nil
}

func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}
