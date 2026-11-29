package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/google/go-containerregistry/pkg/name"
	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/auth/protohelper"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/deployvfs"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/gateway"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/load"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/persistentworker"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/push"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

type deployWorkerHandler struct {
	pusher        *remote.Pusher
	jobs          int
	baseBuilder   *deployvfs.Builder
	pushTransport http.RoundTripper
	// requestMetadata is inherited from the worker startup context. Bazel does
	// not include BUILD_ID in WorkRequest, so this preserves a global
	// --invocation-id / BUILD_ID while allowing a per-request flag to override it.
	requestMetadata protohelper.RequestMetadata

	// casBlobs is the connection pool to the remote CAS and the blob cache in
	// front of it, which lives for the lifetime of the worker so requests that
	// share a blob only fetch it once. It is opened by casSource on the first
	// request that needs it (guarded by casMu) and stays nil when no remote cache
	// is configured.
	casMu    sync.Mutex
	casOpen  bool
	casBlobs *casSources

	// toolSettingsOnce applies the tool settings recorded in a deploy manifest
	// once per worker, from the first request that carries them.
	toolSettingsOnce sync.Once

	// deduplicatedPush holds the process-wide overrides of the deduplicated push
	// settings. An empty field lets each work request's deploy manifest decide, and a
	// work request may override it in turn.
	deduplicatedPush dedupFlags

	// printSpec is the raw process-wide --print value, selecting which references
	// are reported in a work response. Empty keeps the default selection, and a
	// work request may override it in turn.
	printSpec string

	// blobLocations remembers where the deduplicated push has put each shared blob,
	// for the lifetime of the worker: a work request only knows its own destinations,
	// so without it two requests sharing a layer would each upload it into a
	// repository of their own (see dedup_locations.go).
	blobLocations *blobLocations

	// globalSink, when set, redirects every request's operations into a shared
	// local sink (distribution/oci) instead of a registry. It is not
	// concurrency-safe, so access is serialized by sinkMu.
	globalSink sink
	sinkMu     sync.Mutex
}

func newDeployWorkerHandler(ctx context.Context, jobs int, sinkSpec string, deduplicatedPush dedupFlags, printSpec string) (*deployWorkerHandler, error) {
	if err := validateDeduplicatedPushOverride(deduplicatedPush.mode); err != nil {
		return nil, err
	}
	if err := validateDeduplicatedPushContent(deduplicatedPush.content, "--deduplicated-push-content"); err != nil {
		return nil, err
	}
	if _, err := parsePrintFilter(splitCommaList(printSpec)); err != nil {
		return nil, err
	}

	// --jobs is the ceiling on requests in flight to the destination registry.
	// The worker handles several work requests at once, all sharing the pusher
	// and transport built here, so the limit is process-wide by construction.
	registryopts.LimitConcurrencyToJobs(jobs)

	// Configure optional registry gateways. When IMG_REGISTRY_*_GATEWAY is set,
	// push and base-image (pull) requests are routed through the gateway; when
	// unset, WrapTransport returns the base transport unchanged.
	pushTransport, err := registryopts.Transport(gateway.ModePush)
	if err != nil {
		return nil, fmt.Errorf("configuring push transport: %w", err)
	}
	pullTransport, err := registryopts.Transport(gateway.ModePull)
	if err != nil {
		return nil, fmt.Errorf("configuring pull transport: %w", err)
	}

	baseBuilder := deployvfs.NewBuilder(api.DeployManifest{}).
		WithContainerRegistryOptions(registryopts.Default().WithTransport(pullTransport).Remote()...)
	// The remote cache is left out here (needsCAS=false) and opened on demand by
	// casSource: the first work request may carry the remote cache settings in
	// its deploy manifest (see applyToolSettings), which are not known yet.
	//
	// A failure here is a warning, not a fatal error: a request whose layers are
	// all available locally still deploys. The builder configured so far is kept
	// (configureBuilderFromEnv returns it even with an error) -- dropping it would
	// leave every request's Clone() dereferencing nil.
	configuredBuilder, _, err := configureBuilderFromEnv(ctx, baseBuilder, false /* needsCAS */, jobs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to configure VFS from environment: %v\n", err)
	}
	if configuredBuilder != nil {
		baseBuilder = configuredBuilder
	}

	h := &deployWorkerHandler{
		jobs:             jobs,
		baseBuilder:      baseBuilder,
		pushTransport:    pushTransport,
		deduplicatedPush: deduplicatedPush,
		printSpec:        printSpec,
		// Requests arrive one at a time, so a blob's home is settled the first time a
		// request needs it and published for the rest.
		blobLocations: newBlobLocations(true),
	}
	h.requestMetadata, _ = protohelper.RequestMetadataFromContext(ctx)

	if sinkSpec != "" {
		// A global distribution/oci sink redirects every request; no pusher is
		// created because no registry I/O is performed.
		kind, path, err := parseSink(sinkSpec)
		if err != nil {
			return nil, err
		}
		s, err := newSink(kind, path)
		if err != nil {
			return nil, fmt.Errorf("creating global sink: %w", err)
		}
		h.globalSink = s
		return h, nil
	}

	opts := registryopts.Default().WithTransport(pushTransport).WithJobs(jobs).Remote()
	p, err := remote.NewPusher(opts...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to create persistent pusher: %v\n", err)
	}
	h.pusher = p
	return h, nil
}

// Close releases resources held for the lifetime of the worker. Blobs already
// cached on disk are kept for the next run.
func (h *deployWorkerHandler) Close() error {
	h.casMu.Lock()
	defer h.casMu.Unlock()
	return h.casBlobs.Close()
}

// casSource returns the remote-CAS blob source shared by every work request,
// opening it on first use. A work request's deploy manifest may be what names
// the remote cache (see applyToolSettings), so the connection cannot be made
// before the first request arrives. Returns nil when no remote cache is
// configured, which leaves the VFS without a CAS source exactly as before.
//
// The connections outlive the request that opened them, so they carry the
// worker's own request metadata rather than that request's.
func (h *deployWorkerHandler) casSource(ctx context.Context) deployvfs.CASReader {
	h.casMu.Lock()
	defer h.casMu.Unlock()
	if !h.casOpen {
		h.casOpen = true
		sources, err := casSourcesFromEnv(protohelper.WithRequestMetadata(ctx, h.requestMetadata), h.jobs)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to configure the remote cache: %v\n", err)
		}
		h.casBlobs = sources
	}
	return h.casBlobs.reader()
}

func (h *deployWorkerHandler) HandleRequest(ctx context.Context, req persistentworker.WorkRequest) persistentworker.WorkResponse {
	output, err := h.processRequest(ctx, req)
	if err != nil {
		return persistentworker.WorkResponse{
			ExitCode:  1,
			Output:    err.Error(),
			RequestId: req.RequestId,
		}
	}
	return persistentworker.WorkResponse{
		ExitCode:  0,
		Output:    output,
		RequestId: req.RequestId,
	}
}

func (h *deployWorkerHandler) processRequest(ctx context.Context, req persistentworker.WorkRequest) (string, error) {
	opts, err := parseWorkerArgs(req.Arguments)
	if err != nil {
		return "", fmt.Errorf("parsing arguments: %w", err)
	}
	ctx = withWorkerRequestMetadata(ctx, h.requestMetadata, opts.requestFiles, opts.toolInvocationID)

	rawRequest, err := mergeRequestFiles(opts.requestFiles)
	if err != nil {
		return "", err
	}

	var dm api.DeployManifest
	if err := json.Unmarshal(rawRequest, &dm); err != nil {
		return "", fmt.Errorf("unmarshalling deploy manifest: %w", err)
	}

	// The tool settings recorded in the deploy manifest are process-wide (they are
	// read from the environment), so they are applied once, from the first request
	// that carries them. Every request of one build agrees on them: they come from
	// global build settings. Anything the worker's own environment already says
	// wins, which is the usual case under Bazel -- a worker is started by a build,
	// which sets the environment it wants.
	//
	// The registry transports are built before any request arrives, so a recorded
	// insecure setting reaches reference parsing but not the transport's TLS
	// verification. Pass IMG_INSECURE to the worker's environment to get both.
	h.toolSettingsOnce.Do(func() { applyToolSettings(dm.Settings.Tool, os.Stderr) })

	// Resolve the push strategy. The work request's --deduplicated-push* values win
	// over the ones img deploy was started with (more specific beats less specific, as
	// for --registry/--repository), and both override each operation's own settings.
	dedup := opts.deduplicatedPush.or(h.deduplicatedPush)
	dedupSelect, err := newDedupSelector(dedup.mode, dedup.blobRepository, dedup.content, opts.sink != "" || h.globalSink != nil)
	if err != nil {
		return "", err
	}

	// --print follows the same precedence: the work request's value wins over
	// the one img deploy was started with.
	printSpec := opts.printSpec
	if printSpec == "" {
		printSpec = h.printSpec
	}
	printSelection, err := parsePrintFilter(splitCommaList(printSpec))
	if err != nil {
		return "", err
	}

	vfsBuilder := h.baseBuilder.Clone().WithDeployManifest(dm).WithContext(ctx)
	if casReader := h.casSource(ctx); casReader != nil {
		vfsBuilder = vfsBuilder.WithCASReader(casReader)
	}
	for _, layoutPath := range opts.ociLayouts {
		vfsBuilder = vfsBuilder.WithOCILayout(layoutPath)
	}
	for _, spec := range opts.layers {
		vfsBuilder = vfsBuilder.WithLayer(spec)
	}
	if opts.runfilesPrefix != "" {
		vfsBuilder = vfsBuilder.WithRunfilesRootSymlinksPrefix(opts.runfilesPrefix)
	}
	vfs, err := vfsBuilder.Build()
	if err != nil {
		return "", fmt.Errorf("building VFS: %w", err)
	}

	// Sink routing bypasses the pusher/loader/tagger entirely (no registry or
	// daemon network I/O for the destination).
	if h.globalSink != nil {
		if opts.sink != "" {
			return "", fmt.Errorf("--sink cannot be set in a work request when img deploy was started with a global --sink")
		}
		return h.routeGlobalSink(ctx, vfs, dm, opts, printSelection)
	}
	if opts.sink != "" {
		return h.routePerRequestSink(ctx, vfs, dm, opts, printSelection)
	}

	var output strings.Builder

	pushOps, err := dm.PushOperations()
	if err != nil {
		return "", err
	}
	registryTagOps, err := dm.RegistryTagOperations()
	if err != nil {
		return "", err
	}

	// dedupVFS is how the operations that opted into the deduplicated push see the
	// blobs: one view per destination registry, planned across all of them together.
	// Operations that did not opt in keep the plain VFS (see DeployWithExtras).
	//
	// The plan spans this request's destinations only -- another request's are not
	// known yet -- so it is the shared location cache that keeps two requests from
	// uploading the same blob into two repositories.
	var dedupVFS *dedupViews
	if dedupSelect.any(pushOps, registryTagOps) {
		if err := validateDeduplicatedPush(dm.Settings); err != nil {
			return "", err
		}
		dedupVFS, err = prepareDedupPush(ctx, vfs, pushOps, registryTagOps, dedupOptions{
			selector:           dedupSelect,
			blobRepository:     dm.Settings.BlobRepository,
			overrideRegistry:   opts.overrideRegistry,
			overrideRepository: opts.overrideRepository,
			jobs:               h.jobs,
			forbidUpload:       dm.Settings.ForbidLayerPush,
			pushTransport:      h.pushTransport,
			locations:          h.blobLocations,
		})
		if err != nil {
			return "", fmt.Errorf("preparing deduplicated push: %w", err)
		}
	}
	vfsForOperation := func(registry string, base api.BaseCommandOperation) *deployvfs.VFS {
		view := dedupVFS.For(registry, base)
		if view == nil {
			view = vfs
		}
		return view.WithCrossMountRegistryOverride(registry, opts.overrideRegistry)
	}

	if len(pushOps) > 0 {
		refs, err := h.pushOps(ctx, vfs, vfsForOperation, pushOps, dm.Settings.PushStrategy, opts)
		if err != nil {
			return "", fmt.Errorf("push: %w", err)
		}
		printSelection.printPushed(&output, refs)
		// Sign what was pushed, as a one-shot deploy does (and as the sink
		// paths above do): the worker signs per the manifest's per-operation
		// Sign config, since runtime sign overrides are command-line only.
		if err := applySignOperations(ctx, pushOps, dm.Settings, signOptions{
			overrideRegistry:   opts.overrideRegistry,
			overrideRepository: opts.overrideRepository,
			pushTransport:      h.pushTransport,
			jobs:               h.jobs,
			artifacts:          vfs,
		}); err != nil {
			return "", err
		}
	}

	if len(registryTagOps) > 0 {
		tags, err := h.registryTagOps(ctx, vfsForOperation, registryTagOps, dm.Settings.PushStrategy, opts)
		if err != nil {
			return "", fmt.Errorf("registry_tag: %w", err)
		}
		printSelection.printRefs(&output, printKindTag, tags)
	}

	loadOps, err := dm.LoadOperations()
	if err != nil {
		return "", err
	}
	if len(loadOps) > 0 {
		builder := load.NewBuilder(vfs)
		if len(opts.platforms) > 0 {
			builder = builder.WithPlatforms(opts.platforms)
		}
		// Overrides apply only to split-mode load ops (non-empty
		// registry/repository); the loader leaves the rules_oci fallback alone.
		if opts.overrideRegistry != "" {
			builder = builder.WithOverrideRegistry(opts.overrideRegistry)
		}
		if opts.overrideRepository != "" {
			builder = builder.WithOverrideRepository(opts.overrideRepository)
		}
		if _, err := builder.Build().LoadAll(ctx, loadOps); err != nil {
			return "", fmt.Errorf("load: %w", err)
		}
	}

	// Registry counters are process-wide and this worker is long-lived, so the
	// summary covers every request since startup, not just this request.
	registryopts.LogConcurrencySummary(os.Stderr)

	return output.String(), nil
}

// sinkOperations extracts the push, load and registry_tag operations from a
// deploy manifest.
func sinkOperations(dm api.DeployManifest) ([]api.IndexedPushDeployOperation, []api.IndexedLoadDeployOperation, []api.IndexedRegistryTagDeployOperation, error) {
	pushOps, err := dm.PushOperations()
	if err != nil {
		return nil, nil, nil, err
	}
	loadOps, err := dm.LoadOperations()
	if err != nil {
		return nil, nil, nil, err
	}
	tagOps, err := dm.RegistryTagOperations()
	if err != nil {
		return nil, nil, nil, err
	}
	return pushOps, loadOps, tagOps, nil
}

// routeGlobalSink captures a request's operations into the shared global sink.
// Access is serialized because the incremental dir sinks are not concurrency-
// safe, and the sink is flushed after each request so its on-disk state stays
// valid between requests.
func (h *deployWorkerHandler) routeGlobalSink(ctx context.Context, vfs *deployvfs.VFS, dm api.DeployManifest, opts *workerOpts, printSelection printFilter) (string, error) {
	pushOps, loadOps, tagOps, err := sinkOperations(dm)
	if err != nil {
		return "", err
	}
	h.sinkMu.Lock()
	defer h.sinkMu.Unlock()
	refs, err := routeToSink(ctx, h.globalSink, vfs, pushOps, loadOps, tagOps, sinkRouteOptions{
		overrideRegistry:   opts.overrideRegistry,
		overrideRepository: opts.overrideRepository,
	})
	if err != nil {
		return "", err
	}
	// Capture signatures into the shared sink before flushing, so they are
	// included in the sink and (for distribution) in the referrers listings.
	// Runtime sign overrides are command-line only; the worker signs per the
	// manifest's per-operation Sign config discovered from runfiles.
	if err := signIntoSink(ctx, h.globalSink, pushOps, dm.Settings, signOptions{
		overrideRegistry:   opts.overrideRegistry,
		overrideRepository: opts.overrideRepository,
		artifacts:          vfs,
	}); err != nil {
		return "", err
	}
	if err := h.globalSink.Close(); err != nil {
		return "", fmt.Errorf("flushing sink: %w", err)
	}
	return refsOutput(printSelection, refs), nil
}

// routePerRequestSink captures a request's operations into an isolated,
// request-scoped oci-tar/docker-save sink.
func (h *deployWorkerHandler) routePerRequestSink(ctx context.Context, vfs *deployvfs.VFS, dm api.DeployManifest, opts *workerOpts, printSelection printFilter) (string, error) {
	kind, path, err := parseSink(opts.sink)
	if err != nil {
		return "", err
	}
	s, err := newSink(kind, path)
	if err != nil {
		return "", fmt.Errorf("creating sink: %w", err)
	}
	pushOps, loadOps, tagOps, err := sinkOperations(dm)
	if err != nil {
		return "", err
	}
	refs, err := routeToSink(ctx, s, vfs, pushOps, loadOps, tagOps, sinkRouteOptions{
		overrideRegistry:   opts.overrideRegistry,
		overrideRepository: opts.overrideRepository,
	})
	if err != nil {
		s.Close()
		return "", err
	}
	// Capture signatures into the sink before finalizing (see routeGlobalSink).
	if err := signIntoSink(ctx, s, pushOps, dm.Settings, signOptions{
		overrideRegistry:   opts.overrideRegistry,
		overrideRepository: opts.overrideRepository,
		artifacts:          vfs,
	}); err != nil {
		s.Close()
		return "", err
	}
	if err := s.Close(); err != nil {
		return "", fmt.Errorf("finalizing sink: %w", err)
	}
	return refsOutput(printSelection, refs), nil
}

// refsOutput renders the references a sink captured as the work response's
// output. They are all tags: a sink captures no digest references of its own
// (see routeToSink).
func refsOutput(filter printFilter, refs []string) string {
	var output strings.Builder
	filter.printRefs(&output, printKindTag, refs)
	return output.String()
}

// pushOps pushes the operations, serving each one's blobs from vfsForOperation. vfs
// is the plain view, used for anything not tied to a single operation.
func (h *deployWorkerHandler) pushOps(ctx context.Context, vfs *deployvfs.VFS, vfsForOperation func(string, api.BaseCommandOperation) *deployvfs.VFS, ops []api.IndexedPushDeployOperation, strategy string, opts *workerOpts) ([]push.PushedReference, error) {
	uploadBuilder := push.NewBuilder(vfs).
		WithVFSForOperation(func(op api.IndexedPushDeployOperation) push.VFS {
			return vfsForOperation(op.Registry, op.BaseCommandOperation)
		}).
		WithPusher(h.pusher).
		WithJobs(h.jobs).
		WithRemoteOptions(registryopts.Default().WithTransport(h.pushTransport).Remote()...).
		WithReferrerOptions(registryopts.Referrers(h.pushTransport))
	if opts.overrideRegistry != "" {
		uploadBuilder = uploadBuilder.WithOverrideRegistry(opts.overrideRegistry)
	}
	if opts.overrideRepository != "" {
		uploadBuilder = uploadBuilder.WithOverrideRepository(opts.overrideRepository)
	}
	return uploadBuilder.Build().PushAll(ctx, ops, strategy)
}

func (h *deployWorkerHandler) registryTagOps(ctx context.Context, vfsForOperation func(string, api.BaseCommandOperation) *deployvfs.VFS, ops []api.IndexedRegistryTagDeployOperation, strategy string, opts *workerOpts) ([]string, error) {
	if strategy == "bes" {
		return nil, nil
	}
	if h.pusher == nil {
		return nil, fmt.Errorf("no pusher available for registry_tag operations")
	}

	type pushItem struct {
		ref      name.Reference
		taggable remote.Taggable
	}
	var items []pushItem
	var tagNames []string

	for _, op := range ops {
		opRegistry := op.Registry
		if opts.overrideRegistry != "" {
			opRegistry = opts.overrideRegistry
		}
		opRepository := op.Repository
		if opts.overrideRepository != "" {
			opRepository = opts.overrideRepository
		}
		baseRef := opRegistry + "/" + opRepository

		rootHash, err := registryv1.NewHash(op.Root.Digest)
		if err != nil {
			return nil, fmt.Errorf("parsing root digest for registry_tag: %w", err)
		}
		taggable, err := vfsForOperation(op.Registry, op.BaseCommandOperation).Taggable(rootHash)
		if err != nil {
			return nil, fmt.Errorf("locating manifest %s for registry_tag: %w", op.Root.Digest, err)
		}
		for _, tag := range op.Tags {
			ref, err := name.NewTag(baseRef+":"+tag, registryopts.NameOptions()...)
			if err != nil {
				return nil, fmt.Errorf("creating registry_tag ref %q: %w", tag, err)
			}
			items = append(items, pushItem{ref: ref, taggable: taggable})
			tagNames = append(tagNames, ref.String())
		}
	}
	if len(items) == 0 {
		return nil, nil
	}

	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(h.jobs)

	for _, item := range items {
		item := item
		g.Go(func() error {
			return h.pusher.Push(ctx, item.ref, item.taggable)
		})
	}

	if err := g.Wait(); err != nil {
		return nil, fmt.Errorf("applying registry_tag operations: %w", err)
	}
	return tagNames, nil
}

type workerOpts struct {
	requestFiles       []string
	ociLayouts         []string
	layers             []string // raw --layer specs: "digest=path" or bare "path" (raw blob or .cstream)
	runfilesPrefix     string
	overrideRegistry   string
	overrideRepository string
	platforms          []string
	sink               string
	toolInvocationID   string
	// printSpec is this request's raw --print value, selecting which of the
	// references its operations produced are reported back in the work
	// response. Empty defers to the value img deploy was started with.
	printSpec string
	// deduplicatedPush holds this work request's overrides of the deduplicated push
	// settings recorded per operation in its deploy manifest.
	deduplicatedPush dedupFlags
}

func parseWorkerArgs(args []string) (*workerOpts, error) {
	opts := &workerOpts{}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		key, value, hasValue := strings.Cut(arg, "=")

		switch {
		case key == "--request-file":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--request-file requires a value")
				}
				i++
				value = args[i]
			}
			opts.requestFiles = append(opts.requestFiles, value)
		case key == "--oci-layout":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--oci-layout requires a value")
				}
				i++
				value = args[i]
			}
			opts.ociLayouts = append(opts.ociLayouts, value)
		case key == "--layer":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--layer requires a value")
				}
				i++
				value = args[i]
			}
			opts.layers = append(opts.layers, value)
		case key == "--runfiles-root-symlinks-prefix":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--runfiles-root-symlinks-prefix requires a value")
				}
				i++
				value = args[i]
			}
			opts.runfilesPrefix = value
		case key == "--registry":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--registry requires a value")
				}
				i++
				value = args[i]
			}
			opts.overrideRegistry = value
		case key == "--repository":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--repository requires a value")
				}
				i++
				value = args[i]
			}
			opts.overrideRepository = value
		case key == "--platform":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--platform requires a value")
				}
				i++
				value = args[i]
			}
			opts.platforms = strings.Split(value, ",")
			for j, p := range opts.platforms {
				opts.platforms[j] = strings.TrimSpace(p)
			}
		case key == "--sink":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--sink requires a value")
				}
				i++
				value = args[i]
			}
			kind, _, err := parseSink(value)
			if err != nil {
				return nil, err
			}
			if kind.globalOnly() {
				return nil, fmt.Errorf("--sink %q may only be set on the img deploy command line, not in a work request", value)
			}
			opts.sink = value
		case key == "--deduplicated-push":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--deduplicated-push requires a value")
				}
				i++
				value = args[i]
			}
			if err := validateDeduplicatedPushOverride(value); err != nil {
				return nil, err
			}
			opts.deduplicatedPush.mode = value
		case key == "--deduplicated-push-blob-repository":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--deduplicated-push-blob-repository requires a value")
				}
				i++
				value = args[i]
			}
			opts.deduplicatedPush.blobRepository = value
		case key == "--deduplicated-push-content":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--deduplicated-push-content requires a value")
				}
				i++
				value = args[i]
			}
			if err := validateDeduplicatedPushContent(value, "--deduplicated-push-content"); err != nil {
				return nil, err
			}
			opts.deduplicatedPush.content = value
		case key == "--print":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--print requires a value")
				}
				i++
				value = args[i]
			}
			if _, err := parsePrintFilter(splitCommaList(value)); err != nil {
				return nil, err
			}
			opts.printSpec = value
		case key == "--clear-referrers" || key == "--same-type-referrers":
			return nil, errWorkerReferrerFlags
		case key == "--invocation-id" || key == "--invocation_id":
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("%s requires a value", key)
				}
				i++
				value = args[i]
			}
			if value == "" {
				return nil, fmt.Errorf("%s requires a value", key)
			}
			opts.toolInvocationID = value
		case key == "--insecure":
			// The worker builds its transports and pusher once, at startup, so
			// insecure mode cannot be turned on per work request. Reject it
			// instead of silently pushing to https:// after the user asked for
			// plain HTTP.
			if !registryopts.Insecure() {
				return nil, fmt.Errorf("--insecure must be passed when starting the img deploy worker (or set %s=1); it cannot be enabled per work request", registryopts.EnvInsecure)
			}
		}
	}

	if len(opts.requestFiles) == 0 {
		return nil, fmt.Errorf("at least one --request-file is required")
	}
	return opts, nil
}

func withWorkerRequestMetadata(ctx context.Context, defaults protohelper.RequestMetadata, requestFiles []string, toolInvocationID string) context.Context {
	ctx = protohelper.WithRequestMetadata(ctx, defaults)
	ctx = withDeployRequestMetadata(ctx, requestFiles)
	if toolInvocationID != "" {
		ctx = protohelper.WithToolInvocationID(ctx, toolInvocationID)
	}
	return ctx
}

func persistentWorker(ctx context.Context, jobs int, sinkSpec string, deduplicatedPush dedupFlags, printSpec string) error {
	handler, err := newDeployWorkerHandler(ctx, jobs, sinkSpec, deduplicatedPush, printSpec)
	if err != nil {
		return err
	}
	defer handler.Close()
	worker := persistentworker.NewWorker(handler)
	return worker.Run()
}
