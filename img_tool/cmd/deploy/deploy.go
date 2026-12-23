package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/google/go-containerregistry/pkg/name"
	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/auth/credential"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/auth/protohelper"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/auth/registry"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/bytesize"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/cas"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/deployvfs"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/gateway"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/load"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/persistentworker"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/progress"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/proto/blobcache"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/push"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/referrers"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

func DeployProcess(ctx context.Context, args []string) {
	// Check for persistent worker mode before parsing other flags
	processedArgs, isPersistentWorker, err := persistentworker.ParseArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error parsing args: %v\n", err)
		os.Exit(1)
	}
	sinkSpec := extractSinkFlag(processedArgs)
	// A global oci-tar/docker-save sink cannot run under the persistent worker,
	// so specifying one on the command line forces one-shot mode. A global
	// distribution/oci sink is compatible with the worker and is applied to
	// every incoming request.
	if isPersistentWorker && sinkSpec != "" {
		kind, _, err := parseSink(sinkSpec)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if !kind.globalOnly() {
			isPersistentWorker = false
		}
	}
	if isPersistentWorker {
		if err := rejectWorkerReferrerFlags(processedArgs); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		jobs := extractJobsFlag(processedArgs)
		if err := applyProgressMode(extractProgressFlag(processedArgs), true); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if err := persistentWorker(ctx, jobs, sinkSpec, dedupFlags{
			mode:           extractFlag(processedArgs, "--deduplicated-push"),
			blobRepository: extractFlag(processedArgs, "--deduplicated-push-blob-repository"),
			content:        extractFlag(processedArgs, "--deduplicated-push-content"),
		}, extractFlag(processedArgs, "--print")); err != nil {
			fmt.Fprintf(os.Stderr, "Error in persistent worker: %v\n", err)
			os.Exit(1)
		}
		return
	}
	args = processedArgs

	var requestFiles stringSliceFlag
	var runfilesRootSymlinksPrefix string
	var additionalTags stringSliceFlag
	var overrideRegistry string
	var overrideRepository string
	var platforms string
	var ociLayouts stringSliceFlag
	var explicitLayers stringSliceFlag
	var jobs int
	var sink string
	var progressMode string
	var signSettingFiles stringSliceFlag
	var defaultSignSetting string
	var signForce bool
	var signTargetsFlag string
	var deduplicatedPush string
	var deduplicatedPushBlobRepository string
	var deduplicatedPushContent string
	var allowEmpty bool
	var printSpec string
	var clearReferrers bool
	var sameTypeReferrers string

	flagSet := flag.NewFlagSet("deploy", flag.ContinueOnError)
	flagSet.Var(&requestFiles, "request-file", "Deploy manifest JSON request file (can be used multiple times)")
	flagSet.StringVar(&runfilesRootSymlinksPrefix, "runfiles-root-symlinks-prefix", "", "Prefix for runfiles root symlinks")
	flagSet.Var(&additionalTags, "tag", "Additional tag to apply (can be used multiple times)")
	flagSet.Var(&additionalTags, "t", "Additional tag to apply (can be used multiple times)")
	flagSet.StringVar(&overrideRegistry, "registry", "", "Override registry for push and split-mode load operations (load ops with a registry/repository set; the rules_oci tag-only fallback is left unchanged)")
	flagSet.StringVar(&overrideRepository, "repository", "", "Override repository for push and split-mode load operations (load ops with a registry/repository set; the rules_oci tag-only fallback is left unchanged)")
	flagSet.StringVar(&platforms, "platform", "", "Comma-separated list of platforms to load (e.g., linux/amd64). If not set, loads the platform closest to the host (or the single available platform). Use 'all' to load the full multi-platform index. Doesn't affect push, only load.")
	flagSet.Var(&ociLayouts, "oci-layout", "Path to an OCI layout directory, sparse or standard (can be used multiple times)")
	flagSet.Var(&explicitLayers, "layer", "Layer as digest=path or a bare path (can be used multiple times). The file may be a raw compressed layer blob or a compact stream (.cstream), auto-detected. For a bare path: a raw blob is hashed to derive its digest; a .cstream must embed its compressed digest.")
	flagSet.IntVar(&jobs, "jobs", defaultDeployJobs(), "Maximum number of concurrent requests to the destination registry, and of parallel push operations (defaults to GOMAXPROCS)")
	flagSet.StringVar(&sink, "sink", "", "Override the destination of all push/load/registry_tag operations for testing. Format: <type>:<path> where type is one of oci-tar, docker-save, oci, distribution, distribution-flat. No registry or daemon network I/O is performed.")
	flagSet.StringVar(&progressMode, "progress", "", "How to report progress on stderr: 'bar' (interactive progress bars), 'log' (one crane-style line per blob), 'none', or 'auto' (default: bars on a terminal, log lines otherwise). Overridable with $IMG_PROGRESS.")
	flagSet.BoolVar(&allowEmpty, "allow-empty", false, "Exit successfully when the deploy manifest contains no operations, instead of reporting it as an error. Used for deployments that are empty by construction.")
	flagSet.StringVar(&printSpec, "print", "", "Which of the references the deploy produced are printed to stdout, one per line: a comma-separated list of 'tag' (tag references), 'manifest' (digest references of the manifests pushed in their own right) and 'referrer' (digest references of the manifests pushed as attachments of another manifest, such as SBOMs), or 'all' for every kind, or 'none' to print nothing. Defaults to 'tag,manifest'.")
	flagSet.BoolVar(&clearReferrers, "clear-referrers", false, "Before pushing anything, remove the referrers (SBOMs, signatures, attestations, ...) that the registry already lists for every manifest this deploy attaches referrers to, as it does if the same manifest was pushed before. Referrers this deploy pushes again stay, and so do the referrers of subjects it attaches nothing to. Removing a referrer deletes its manifest (and removes it from the referrers tag on registries without the referrers API), as well as the referrers it has in turn. Needs permission to delete manifests. Ignored when --sink is set, and for the bes push strategy.")
	flagSet.StringVar(&sameTypeReferrers, "same-type-referrers", sameTypeReferrersAppend, "What to do with the referrers that a manifest already has of a kind this deploy attaches to it, as it does if the same manifest was pushed before: 'append' keeps them next to the new ones, 'replace' removes them before pushing anything (as --clear-referrers does, but only for those kinds). A kind is an artifact type, refined by the predicate type of a Sigstore bundle, so a cosign signature doesn't replace a cosign attestation. --clear-referrers removes referrers of every kind.")
	flagSet.Var(&signSettingFiles, "sign_setting_file", "Additional sign_setting config file to ingest for signing (can be used multiple times)")
	flagSet.StringVar(&defaultSignSetting, "default_sign_setting", "", "Default sign_setting for operations without one: a path to a config file, or sha256:<hex> referencing a discovered setting")
	flagSet.BoolVar(&signForce, "sign_force", false, "Sign every push operation using the default sign_setting, even operations not configured to sign at build time")
	flagSet.StringVar(&signTargetsFlag, "sign_targets", "", "Override which descriptors are signed: a comma-separated list of roots,child_manifests,referrers,sbom_attestations or 'all' (the first three)")
	flagSet.StringVar(&deduplicatedPush, "deduplicated-push", "", "Override the deploy manifest's deduplicated_push setting: 'enabled' checks which manifests the registry already has, uploads each blob several repositories need to just one of them, and cross-mounts it into the others; 'best_effort' does the same but uploads a layer's bytes the ordinary way where the registry refuses to mount it; 'disabled' pushes each manifest independently. 'enabled' requires a registry that supports cross-repository blob mounting: where mounting is refused, an opted-in push fails rather than uploading the blob into every repository. Empty (default) uses the deploy manifest's setting. Ignored when --sink is set.")
	flagSet.StringVar(&deduplicatedPushBlobRepository, "deduplicated-push-blob-repository", "", "Override the deploy manifest's deduplicated_push_blob_repository setting: the repository within each destination registry that every shared blob is uploaded to and cross-mounted from. Empty (default) uses the deploy manifest's setting, where empty in turn lets the deploy pick a home repository per blob.")
	flagSet.StringVar(&deduplicatedPushContent, "deduplicated-push-content", "", "Override the deploy manifest's deduplicated_push_content setting: 'blobs' uploads a shared blob to its home repository and nothing else; 'blobs_and_artificial_manifests' also uploads a config blob and creates a manifest referencing the blob there, for registries that only expose a blob to other repositories once a manifest references it. Empty (default) uses the deploy manifest's setting.")

	if err := flagSet.Parse(args); err != nil {
		flagSet.Usage()
		os.Exit(1)
	}

	if flagSet.NArg() != 0 {
		flagSet.Usage()
		os.Exit(1)
	}

	if len(requestFiles) == 0 {
		fmt.Fprintln(os.Stderr, "Error: at least one --request-file is required")
		flagSet.Usage()
		os.Exit(1)
	}

	if err := applyProgressMode(progressMode, false); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		flagSet.Usage()
		os.Exit(1)
	}

	printSelection, err := parsePrintFilter(splitCommaList(printSpec))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		flagSet.Usage()
		os.Exit(1)
	}

	referrerPolicy, err := parseReferrerPolicy(clearReferrers, sameTypeReferrers)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		flagSet.Usage()
		os.Exit(1)
	}

	// Parse platforms
	var platformList []string
	if platforms != "" {
		platformList = strings.Split(platforms, ",")
		// Trim whitespace from each platform
		for i, p := range platformList {
			platformList[i] = strings.TrimSpace(p)
		}
	}

	// Read and merge all request files
	rawRequest, err := mergeRequestFiles(requestFiles)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	ctx = withDeployRequestMetadata(ctx, requestFiles)

	opts := DeployOptions{
		AdditionalTags:             []string(additionalTags),
		OverrideRegistry:           overrideRegistry,
		OverrideRepository:         overrideRepository,
		PlatformList:               platformList,
		RunfilesRootSymlinksPrefix: runfilesRootSymlinksPrefix,
		OCILayouts:                 []string(ociLayouts),
		Layers:                     []string(explicitLayers),
		Jobs:                       jobs,
		Sink:                       sink,
		AllowEmpty:                 allowEmpty,
		Print:                      printSelection,
		Referrers:                  referrerPolicy,
		SignSettingFiles:           []string(signSettingFiles),
		DefaultSignSetting:         defaultSignSetting,
		SignForce:                  signForce,
		SignTargets:                splitCommaList(signTargetsFlag),
		DeduplicatedPush: dedupFlags{
			mode:           deduplicatedPush,
			blobRepository: deduplicatedPushBlobRepository,
			content:        deduplicatedPushContent,
		},
	}

	// One live region for the whole deploy: its header counts everything it
	// pushes, uploads and loads, and its summary line is left behind at the end.
	endProgress := progress.Begin("deploy")
	err = DeployWithExtras(ctx, rawRequest, opts)
	endProgress(err)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error during deploy: %v\n", err)
		os.Exit(1)
	}
}

func withDeployRequestMetadata(ctx context.Context, requestFiles []string) context.Context {
	requestMetadata, _ := protohelper.RequestMetadataFromContext(ctx)
	requestMetadata.ActionMnemonic = "ImgDeploy"
	requestMetadata.ActionID = "rules_img:deploy"
	requestMetadata.TargetID = "rules_img"
	if len(requestFiles) > 0 {
		logicalRequest := strings.Join(requestFiles, ",")
		requestMetadata.ActionID += ":" + logicalRequest
		requestMetadata.TargetID = logicalRequest
	}
	return protohelper.WithRequestMetadata(ctx, requestMetadata)
}

// mergeRequestFiles reads multiple deploy manifest files and merges them into a single manifest.
// Operations are concatenated; settings from the last file win.
func mergeRequestFiles(paths []string) ([]byte, error) {
	if len(paths) == 1 {
		raw, err := os.ReadFile(paths[0])
		if err != nil {
			return nil, fmt.Errorf("reading request file %s: %w", paths[0], err)
		}
		return raw, nil
	}

	var merged api.DeployManifest
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("reading request file %s: %w", p, err)
		}
		var dm api.DeployManifest
		if err := json.Unmarshal(raw, &dm); err != nil {
			return nil, fmt.Errorf("parsing request file %s: %w", p, err)
		}
		merged.Operations = append(merged.Operations, dm.Operations...)
		merged.Settings = dm.Settings
	}

	out, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("marshalling merged manifest: %w", err)
	}
	return out, nil
}

// DeployOptions contains all configuration for a deploy operation.
type DeployOptions struct {
	AdditionalTags             []string
	OverrideRegistry           string
	OverrideRepository         string
	PlatformList               []string
	RunfilesRootSymlinksPrefix string
	OCILayouts                 []string
	Layers                     []string // raw --layer specs: "digest=path" or bare "path" (raw blob or .cstream)
	Jobs                       int
	Sink                       string
	AllowEmpty                 bool

	// Print selects which of the references the deploy produced are written to
	// stdout. The zero value prints all of them.
	Print printFilter

	// Referrers says what to do with the referrers that the subjects this
	// deploy attaches referrers to already have.
	Referrers referrerPolicy

	// Signing options.
	SignSettingFiles   []string // extra sign_setting config files to ingest
	DefaultSignSetting string   // path or "sha256:<hex>" default setting
	SignForce          bool     // sign all push ops using the default setting
	SignTargets        []string // override sign-target selection (roots/child_manifests/referrers/all)

	// DeduplicatedPush overrides the deploy manifest's deduplicated_push settings.
	DeduplicatedPush dedupFlags
}

// dedupFlags are the run-time overrides of the deduplicated push settings recorded
// per operation in the deploy manifest. An empty field inherits the operation's own
// value. They travel together because they are one setting with three parts, and
// because the persistent worker takes the whole set twice: once at startup and once
// per work request.
type dedupFlags struct {
	// mode overrides deduplicated_push: "enabled", "best_effort", "disabled" or "".
	mode string
	// blobRepository overrides deduplicated_push_blob_repository: the repository every
	// shared blob is uploaded to and mounted from.
	blobRepository string
	// content overrides deduplicated_push_content: "blobs",
	// "blobs_and_artificial_manifests" or "".
	content string
}

// or returns the more specific of two sets of overrides, field by field: a work
// request's value beats the one `img deploy` was started with, as --registry and
// --repository do.
func (f dedupFlags) or(fallback dedupFlags) dedupFlags {
	if f.mode == "" {
		f.mode = fallback.mode
	}
	if f.blobRepository == "" {
		f.blobRepository = fallback.blobRepository
	}
	if f.content == "" {
		f.content = fallback.content
	}
	return f
}

type deployOperations struct {
	pushes []api.IndexedPushDeployOperation
	loads  []api.IndexedLoadDeployOperation
	tags   []api.IndexedRegistryTagDeployOperation
}

// Check the entire request before routing any operation. A later bad destination
// must not leave an earlier push, referrer deletion, or sink write behind.
func parseDeployOperations(dm api.DeployManifest, overrideRegistry, overrideRepository string, extraTags []string, sink bool) (deployOperations, error) {
	pushes, err := dm.PushOperations()
	if err != nil {
		return deployOperations{}, err
	}
	loads, err := dm.LoadOperations()
	if err != nil {
		return deployOperations{}, err
	}
	tags, err := dm.RegistryTagOperations()
	if err != nil {
		return deployOperations{}, err
	}
	// Only serialized destinations have to round-trip through Docker's name
	// parser. Registry operations keep their explicit host all the way to I/O.
	check := func(target api.PushTarget, digest string, extra []string, serialize bool) error {
		host := overrideOr(target.Registry, overrideRegistry)
		path := overrideOr(target.Repository, overrideRepository)
		ref, err := registryopts.NewDigest(host, path, digest)
		if err != nil {
			return err
		}
		for _, tags := range [][]string{target.Tags, extra} {
			for _, tag := range tags {
				if _, err := registryopts.NewTag(host, path, tag); err != nil {
					return err
				}
			}
		}
		if serialize {
			return registryopts.CheckRoundTrip(ref.Context(), host+"/"+path)
		}
		return nil
	}
	for _, op := range pushes {
		extra := extraTags
		if op.Referrer && !sink {
			extra = nil
		}
		if err := check(op.PushTarget, op.Root.Digest, extra, sink); err != nil {
			return deployOperations{}, fmt.Errorf("push operation %d: invalid registry destination: %w", op.I, err)
		}
	}
	for _, op := range tags {
		if err := check(op.PushTarget, op.Root.Digest, nil, sink); err != nil {
			return deployOperations{}, fmt.Errorf("registry_tag operation %d: invalid registry destination: %w", op.I, err)
		}
	}
	for _, op := range loads {
		if err := api.ValidateLoadDestination(op.Registry, op.Repository); err != nil {
			return deployOperations{}, fmt.Errorf("load operation %d: %w", op.I, err)
		}
		if op.Registry != "" {
			target := api.PushTarget{Registry: op.Registry, Repository: op.Repository, Tags: op.Tags}
			if err := check(target, op.Root.Digest, nil, true); err != nil {
				return deployOperations{}, fmt.Errorf("load operation %d: invalid registry destination: %w", op.I, err)
			}
		}
		// Extra load tags and verbatim names are complete references, not
		// bare tags. They are unaffected by registry/repository overrides.
		names := extraTags
		if op.Registry == "" {
			names = slices.Concat(op.Tags, extraTags)
		}
		if _, err := api.NormalizeLoadReferences(names); err != nil {
			return deployOperations{}, fmt.Errorf("load operation %d: %w", op.I, err)
		}
	}
	return deployOperations{pushes: pushes, loads: loads, tags: tags}, nil
}

func DeployWithExtras(ctx context.Context, rawRequest []byte, opts DeployOptions) error {
	// --jobs is the ceiling on requests in flight to the destination registry.
	registryopts.LimitConcurrencyToJobs(opts.Jobs)

	var req api.DeployManifest
	decoder := json.NewDecoder(bytes.NewReader(rawRequest))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return fmt.Errorf("unmarshalling deploy manifest file: %w", err)
	}
	ops, err := parseDeployOperations(req, opts.OverrideRegistry, opts.OverrideRepository, opts.AdditionalTags, opts.Sink != "")
	if err != nil {
		return err
	}
	pushOperations, loadOperations, registryTagOperations := ops.pushes, ops.loads, ops.tags
	applyToolSettings(req.Settings.Tool, os.Stderr)

	// Resolve the push strategy before the VFS is built: the deduplicated strategy
	// registers its own cross-mount sources (per still-missing manifest, after
	// asking the registry) instead of the blanket ones below. It is decided per
	// operation, so a deploy can mix destinations that cross-mount blobs with ones
	// that do not.
	dedupSelect, err := newDedupSelector(opts.DeduplicatedPush.mode, opts.DeduplicatedPush.blobRepository, opts.DeduplicatedPush.content, opts.Sink != "")
	if err != nil {
		return err
	}
	if err := validateDeduplicatedPushOperations(ops, dedupSelect, req.Settings, opts.OverrideRegistry); err != nil {
		return err
	}
	var staging stagingPlan
	// ForbidLayerPush skips pre-uploads, not mounts from an already-staged
	// repository. With BES and uploads forbidden neither step runs here.
	if req.Settings.BlobRepository != "" && opts.Sink == "" && !(req.Settings.PushStrategy == "bes" && req.Settings.ForbidLayerPush) {
		staging, err = planStagingBlobs(stagingPushOperations(pushOperations, dedupSelect), req.Settings.BlobRepository, opts.OverrideRegistry)
		if err != nil {
			return err
		}
	}

	// Configure optional registry gateways. When IMG_REGISTRY_*_GATEWAY is set,
	// push requests and base-image (pull) reads are routed through the gateway.
	// When unset, WrapTransport returns the base transport unchanged.
	pushTransport, err := registryopts.Transport(gateway.ModePush)
	if err != nil {
		return fmt.Errorf("configuring push transport: %w", err)
	}
	pullTransport, err := registryopts.Transport(gateway.ModePull)
	if err != nil {
		return fmt.Errorf("configuring pull transport: %w", err)
	}

	vfsBuilder := deployvfs.NewBuilder(req).
		WithContainerRegistryOptions(registryopts.Default().WithTransport(pullTransport).Remote()...).
		WithContext(ctx)
	hasLazyStrategy := false
	baseOps, err := req.BaseOperations()
	if err != nil {
		return fmt.Errorf("checking operations for lazy strategy: %w", err)
	}
	for _, op := range baseOps {
		var strategy string
		switch op.Command {
		case "push":
			strategy = req.Settings.PushStrategy
		case "load":
			strategy = req.Settings.LoadStrategy
		}
		if strategy == "lazy" {
			hasLazyStrategy = true
			break
		}
	}
	vfsBuilder, casBlobs, err := configureBuilderFromEnv(ctx, vfsBuilder, hasLazyStrategy, opts.Jobs)
	if err != nil {
		return err
	}
	defer casBlobs.Close()
	if opts.RunfilesRootSymlinksPrefix != "" {
		vfsBuilder = vfsBuilder.WithRunfilesRootSymlinksPrefix(opts.RunfilesRootSymlinksPrefix)
	}
	for _, layoutPath := range opts.OCILayouts {
		vfsBuilder = vfsBuilder.WithOCILayout(layoutPath)
	}
	for _, spec := range opts.Layers {
		vfsBuilder = vfsBuilder.WithLayer(spec)
	}
	// Already staged layers need no local bytes. Bind the mount source only
	// on the destination's view, not on this shared VFS.
	for _, item := range staging.blobs {
		vfsBuilder.WithStagedLayer(item.digest.String())
	}
	vfs, err := vfsBuilder.Build()
	if err != nil {
		return fmt.Errorf("building VFS: %w", err)
	}

	// When a --sink override is active, capture every operation into the local
	// sink instead of pushing to a registry or loading into a daemon. This
	// performs no registry/daemon network I/O for the destination (source blobs
	// are still resolved from the VFS as usual).
	if opts.Sink != "" {
		return deployToSink(ctx, opts.Sink, vfs, casBlobs, pushOperations, loadOperations, registryTagOperations, req.Settings, opts)
	}

	if len(pushOperations) == 0 && len(loadOperations) == 0 && len(registryTagOperations) == 0 {
		if opts.AllowEmpty {
			fmt.Fprintln(os.Stderr, "No push, load, or registry_tag operations found in deploy manifest. Doing nothing.")
			return nil
		}
		return fmt.Errorf("no push, load, or registry_tag operations found in deploy manifest")
	}

	// Defer tags for signed images to registry_tag operations so they are written
	// after signing. The --sink path handled above writes everything locally
	// before finalizing, so tag ordering does not matter there.
	var pushExtraTags []string
	ops, pushExtraTags = deferSignedTags(ops, opts.AdditionalTags, opts.SignForce)
	pushOperations, registryTagOperations = ops.pushes, ops.tags

	// check if any operation requires a blob cache endpoint
	var blobcacheClient blobcache.BlobsClient
	haveBlobCacheCient := false
	if len(pushOperations) > 0 && req.Settings.PushStrategy == "cas_registry" {
		blobcacheEndpoint := os.Getenv("IMG_BLOB_CACHE_ENDPOINT")
		if blobcacheEndpoint == "" {
			return fmt.Errorf("IMG_BLOB_CACHE_ENDPOINT environment variable must be set for cas_registry push strategy")
		}
		credHelper := credentialHelperInstance()
		grpcClientConn, err := protohelper.Client(blobcacheEndpoint, credHelper)
		if err != nil {
			return fmt.Errorf("Failed to create gRPC client connection: %w", err)
		}
		blobcacheClient = blobcache.NewBlobsClient(grpcClientConn)
		haveBlobCacheCient = true
	}

	// Create a pusher for registry_tag operations only.
	// Push operations use an internally-created pusher in PushAll (with progress tracking).
	var pusher *remote.Pusher
	if len(registryTagOperations) > 0 && req.Settings.PushStrategy != "bes" {
		pusher, err = remote.NewPusher(registryopts.Default().WithTransport(pushTransport).WithJobs(opts.Jobs).Remote()...)
		if err != nil {
			return fmt.Errorf("creating pusher: %w", err)
		}
	}

	// Report how concurrent the registry traffic got (opt-in, see
	// registryopts.EnvLogConcurrency), including on the failure paths below.
	defer registryopts.LogConcurrencySummary(os.Stderr)

	signOpts := signOptions{
		settingFiles:       opts.SignSettingFiles,
		defaultSetting:     opts.DefaultSignSetting,
		force:              opts.SignForce,
		targetOverride:     opts.SignTargets,
		overrideRegistry:   opts.OverrideRegistry,
		overrideRepository: opts.OverrideRepository,
		pushTransport:      pushTransport,
		jobs:               opts.Jobs,
		artifacts:          vfs,
	}

	// Removing existing referrers has to be done with before the first referrer
	// is written, and has to know every referrer this deploy writes, signatures
	// included: so these are made first, and pushed after their subjects.
	var signed []signedArtifacts
	var referrerWriter *referrers.Writer
	signedEarly := false
	if opts.Referrers.removes() && len(pushOperations) > 0 {
		if req.Settings.PushStrategy == "bes" {
			fmt.Fprintln(os.Stderr, "warning: --clear-referrers and --same-type-referrers=replace are ignored for the bes push strategy")
		} else {
			signed, err = signForRegistry(ctx, pushOperations, req.Settings, signOpts)
			if err != nil {
				return err
			}
			signedEarly = true
			plan := newReferrerPlan()
			if err := plan.addPushOperations(pushOperations, vfs, opts.OverrideRegistry, opts.OverrideRepository); err != nil {
				return err
			}
			if err := plan.addSignatures(signed); err != nil {
				return err
			}
			if referrerWriter, err = newReferrerWriter(pushTransport, opts.Jobs); err != nil {
				return err
			}
			if err := plan.removeExisting(ctx, referrerWriter, opts.Referrers, opts.Jobs, os.Stderr); err != nil {
				return err
			}
		}
	}

	var pushedRefs []push.PushedReference
	// groupCtx is cancelled once g.Wait returns; keep the outer ctx for work after it (registry_tag ops).
	g, groupCtx := errgroup.WithContext(ctx)

	// Blob staging happens synchronously, before the manifest push, so that the
	// push can cross-mount the blobs instead of uploading their bytes to every real
	// repository.
	//
	// dedupViews is how the operations that opted into the deduplicated push see the
	// blobs: one view per destination registry, planned across *all* of them together,
	// so a blob several repositories of one registry need is uploaded there once and
	// cross-mounted into the rest. Operations that did not opt in keep the plain VFS
	// -- handing them a mount-only layer would fail their push on a registry that does
	// not cross-mount blobs -- and keep the build-time staging flow below, which is why
	// the two are not exclusive: a deploy can mix them, and the operations that opted
	// out must be pushed exactly as they would be without the strategy.
	var dedupVFS *dedupViews
	if dedupSelect.any(pushOperations, registryTagOperations) {
		dedupVFS, err = prepareDedupPush(ctx, vfs, pushOperations, registryTagOperations, dedupOptions{
			selector:           dedupSelect,
			blobRepository:     req.Settings.BlobRepository,
			overrideRegistry:   opts.OverrideRegistry,
			overrideRepository: opts.OverrideRepository,
			jobs:               opts.Jobs,
			forbidUpload:       req.Settings.ForbidLayerPush,
			pushTransport:      pushTransport,
			// One-shot: every destination this deploy will ever have is in the plan
			// below, so the cache has no second deploy to agree with. It is passed all
			// the same, so that both entry points resolve a blob's home through the one
			// mechanism (see dedup_locations.go).
			locations: newBlobLocations(false),
		})
		if err != nil {
			return fmt.Errorf("preparing deduplicated push: %w", err)
		}
	}
	// Skipped when layer pushes are forbidden: the blobs are then expected to
	// already be in the registry (e.g. pushed at build time).
	if !req.Settings.ForbidLayerPush && len(staging.blobs) > 0 {
		if err := preUploadStagingBlobs(ctx, vfs, staging.blobs, opts.Jobs, pushTransport); err != nil {
			return fmt.Errorf("pre-uploading blobs to staging repository %q: %w", req.Settings.BlobRepository, err)
		}
	}
	staged := make(map[string]*deployvfs.VFS, len(staging.mounts))
	for registry, plan := range staging.mounts {
		staged[registry] = vfs.WithCrossMountPlan(plan)
	}
	// Apply the registry override to same-registry mount hints as well as the push
	// destination, so authentication requests pull access to the source repository.
	// Each operation gets its own view; fallback reads keep their original sources.
	vfsForOperation := func(registry string, base api.BaseCommandOperation) *deployvfs.VFS {
		view := dedupVFS.For(registry, base)
		if !dedupSelect.enabled(base) {
			view = staged[overrideOr(registry, opts.OverrideRegistry)]
		}
		if view == nil {
			view = vfs
		}
		return view.WithCrossMountRegistryOverride(registry, opts.OverrideRegistry)
	}

	if len(pushOperations) > 0 {
		uploadBuilder := push.NewBuilder(vfs).
			WithVFSForOperation(func(op api.IndexedPushDeployOperation) push.VFS {
				return vfsForOperation(op.Registry, op.BaseCommandOperation)
			}).
			WithJobs(opts.Jobs).
			WithRemoteOptions(registryopts.Default().WithTransport(pushTransport).Remote()...).
			WithReferrerOptions(registryopts.Referrers(pushTransport))
		if haveBlobCacheCient {
			uploadBuilder = uploadBuilder.WithBlobcacheClient(blobcacheClient)
		}
		if opts.OverrideRegistry != "" {
			uploadBuilder = uploadBuilder.WithOverrideRegistry(opts.OverrideRegistry)
		}
		if opts.OverrideRepository != "" {
			uploadBuilder = uploadBuilder.WithOverrideRepository(opts.OverrideRepository)
		}
		if len(pushExtraTags) > 0 {
			uploadBuilder = uploadBuilder.WithExtraTags(pushExtraTags)
		}
		uploader := uploadBuilder.Build()

		g.Go(func() error {
			refs, err := uploader.PushAll(groupCtx, pushOperations, req.Settings.PushStrategy)
			if err != nil {
				return err
			}
			pushedRefs = refs
			return nil
		})
	}
	if len(loadOperations) > 0 {
		g.Go(func() error {
			builder := load.NewBuilder(vfs)
			if len(opts.PlatformList) > 0 {
				builder = builder.WithPlatforms(opts.PlatformList)
			}
			if len(opts.AdditionalTags) > 0 {
				builder = builder.WithExtraTags(opts.AdditionalTags)
			}
			// Overrides apply only to split-mode load ops (non-empty
			// registry/repository); the loader leaves the rules_oci fallback alone.
			if opts.OverrideRegistry != "" {
				builder = builder.WithOverrideRegistry(opts.OverrideRegistry)
			}
			if opts.OverrideRepository != "" {
				builder = builder.WithOverrideRepository(opts.OverrideRepository)
			}
			// LoadAll prints the loaded tags itself, so we discard the return value
			_, err := builder.Build().LoadAll(groupCtx, loadOperations)
			return err
		})
	}

	if err := g.Wait(); err != nil {
		return fmt.Errorf("deploying images: %w", err)
	}

	printBlobStats(vfs, casBlobs)

	// Print the pushed references to stdout, one per line, as --print selects.
	opts.Print.printPushed(os.Stdout, pushedRefs)
	// Note: loadedTags are already printed by the loader itself

	// Sign pushed artifacts (referrers require the subjects to already exist in
	// the registry, so this runs after the push errgroup completes), or push the
	// signatures made before.
	switch {
	case signedEarly:
		if len(signed) > 0 {
			if err := pushSignatures(ctx, referrerWriter, signed); err != nil {
				return err
			}
		}
	case len(pushOperations) > 0:
		if err := applySignOperations(ctx, pushOperations, req.Settings, signOpts); err != nil {
			return err
		}
	}

	if len(registryTagOperations) > 0 {
		extraTagNames, err := applyRegistryTagOperations(ctx, vfsForOperation, pusher, registryTagOperations, req.Settings.PushStrategy, opts.OverrideRegistry, opts.OverrideRepository, opts.Jobs)
		if err != nil {
			return err
		}
		opts.Print.printRefs(os.Stdout, printKindTag, extraTagNames)
	}

	return nil
}

// applyRegistryTagOperations writes tags from registry_tag ops (including tags
// deferred by deferSignedTags) onto manifests pushed by an earlier push op. If
// multiple ops target the same tag, it is written once using the last op. Under
// the `bes` strategy the BES syncer is responsible for this, so we no-op.
func applyRegistryTagOperations(ctx context.Context, vfsForOperation func(string, api.BaseCommandOperation) *deployvfs.VFS, pusher *remote.Pusher, ops []api.IndexedRegistryTagDeployOperation, strategy, overrideRegistry, overrideRepository string, jobs int) ([]string, error) {
	if strategy == "bes" {
		return nil, nil
	}

	type pushItem struct {
		ref      name.Reference
		taggable remote.Taggable
	}
	var items []pushItem
	var tagNames []string
	itemOf := map[string]int{}

	for _, op := range ops {
		opRegistry := op.Registry
		if overrideRegistry != "" {
			opRegistry = overrideRegistry
		}
		opRepository := op.Repository
		if overrideRepository != "" {
			opRepository = overrideRepository
		}
		baseRef := registryopts.DisplayRepository(opRegistry, opRepository)

		rootHash, err := registryv1.NewHash(op.Root.Digest)
		if err != nil {
			return nil, fmt.Errorf("parsing root digest for registry_tag on %s: %w", baseRef, err)
		}
		taggable, err := vfsForOperation(op.Registry, op.BaseCommandOperation).Taggable(rootHash)
		if err != nil {
			return nil, fmt.Errorf("locating manifest %s for registry_tag on %s: %w", op.Root.Digest, baseRef, err)
		}
		for _, tag := range op.Tags {
			ref, err := registryopts.NewTag(opRegistry, opRepository, tag)
			if err != nil {
				return nil, fmt.Errorf("creating registry_tag ref %q: %w", tag, err)
			}
			if i, ok := itemOf[ref.Name()]; ok {
				items[i].taggable = taggable
				continue
			}
			itemOf[ref.Name()] = len(items)
			items = append(items, pushItem{ref: ref, taggable: taggable})
			tagNames = append(tagNames, baseRef+":"+tag)
		}
	}
	if len(items) == 0 {
		return nil, nil
	}

	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(max(jobs, 1)) // a limit of 0 would block forever

	for _, item := range items {
		item := item
		g.Go(func() error {
			return pusher.Push(ctx, item.ref, item.taggable)
		})
	}

	if err := g.Wait(); err != nil {
		return nil, fmt.Errorf("applying registry_tag operations: %w", err)
	}
	sort.Strings(tagNames)
	return tagNames, nil
}

type stagedBlob struct {
	repo   name.Repository
	digest registryv1.Hash
}

type stagingPlan struct {
	blobs  []stagedBlob
	mounts map[string]deployvfs.CrossMountPlan
}

// Resolve the upload and mount together, before any referrers are removed.
// Registry includes the repository prefix; two destinations can stage the
// same digest under different paths, even on the same host.
func planStagingBlobs(ops []api.IndexedPushDeployOperation, blobRepository, overrideRegistry string) (stagingPlan, error) {
	plan := stagingPlan{mounts: make(map[string]deployvfs.CrossMountPlan)}
	for _, op := range ops {
		registry := overrideOr(op.Registry, overrideRegistry)
		repo, err := registryopts.NewRepository(registry, blobRepository)
		if err != nil {
			return stagingPlan{}, fmt.Errorf("push operation %d: invalid staging repository %q: %w", op.I, blobRepository, err)
		}
		sources := plan.mounts[registry].Sources
		if sources == nil {
			sources = make(map[string]api.CrossMountSource)
			plan.mounts[registry] = deployvfs.CrossMountPlan{Sources: sources}
		}
		for _, manifest := range op.Manifests {
			for _, layer := range manifest.LayerBlobs {
				if _, found := sources[layer.Digest]; found {
					continue
				}
				h, err := registryv1.NewHash(layer.Digest)
				if err != nil {
					return stagingPlan{}, fmt.Errorf("parsing layer digest %s: %w", layer.Digest, err)
				}
				sources[layer.Digest] = api.CrossMountSource{Registry: registry, Repository: blobRepository}
				plan.blobs = append(plan.blobs, stagedBlob{repo: repo, digest: h})
			}
		}
	}
	return plan, nil
}

// preUploadStagingBlobs uploads the planned blobs through the configured push gateway.
func preUploadStagingBlobs(ctx context.Context, vfs *deployvfs.VFS, items []stagedBlob, jobs int, pushTransport http.RoundTripper) (retErr error) {
	if jobs < 1 {
		jobs = 1
	}
	progressCtx, progCh, finishProgress := progress.TrackTransfers(ctx, "staged", "staging")
	defer func() { finishProgress(retErr) }()
	pusher, err := remote.NewPusher(append(registryopts.Default().WithTransport(pushTransport).WithJobs(jobs).Remote(), remote.WithProgress(progCh))...)
	if err != nil {
		return fmt.Errorf("creating pusher: %w", err)
	}

	// Each upload's row gets a byte bar: its reads are counted, and the registry
	// transport completes it if the registry turns out to have the blob.
	blobs := progress.NewBlobs()
	tasks := make([]*progress.Task, len(items))
	for i, it := range items {
		tasks[i] = progress.NewTask(progressCtx, progress.ShortDigest(it.digest.String()), "blob")
		tasks[i].SetArtifact(it.repo.String())
		if size, err := vfs.SizeOf(it.digest); err == nil {
			tasks[i].TrackBlobs(blobs, registryopts.BlobRepository(it.repo), []string{it.digest.String()}, []int64{size})
		}
	}
	if blobs != nil {
		ctx = registryopts.WithBlobObserver(ctx, blobs)
	}

	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(jobs)
	for i, it := range items {
		it, task := it, tasks[i]
		g.Go(func() (err error) {
			task.Start("")
			defer func() { task.Done(err) }()
			layer, err := vfs.WithReadObserver(blobs.ReadObserver(registryopts.BlobRepository(it.repo))).RawLayer(it.digest)
			if err != nil {
				return fmt.Errorf("resolving blob %s: %w", it.digest, err)
			}
			if err := pusher.Upload(ctx, it.repo, layer); err != nil {
				return fmt.Errorf("uploading blob %s to %s: %w", it.digest, it.repo, err)
			}
			return nil
		})
	}
	return g.Wait()
}

// printBlobStats reports where the deployed blobs came from, and how the remote
// cache did, on stderr.
func printBlobStats(vfs *deployvfs.VFS, casBlobs *casSources) {
	stats := vfs.Stats()
	fmt.Fprintf(os.Stderr, "    blob transfers: %d from disk, %d from disk cache, %d from container registry, %d from remote cache, %d from compact stream\n", stats.BlobsFromLocalDisk.Load(), stats.BlobsFromDiskCache.Load(), stats.BlobsFromRegistry.Load(), stats.BlobsFromRemoteCache.Load(), stats.BlobsFromCompactStream.Load())
	if casBlobs == nil {
		return
	}
	if casBlobs.pool != nil {
		// Transient remote cache failures are retried; say so, because a deploy
		// that took a suspiciously long time is usually explained here.
		if retries := casBlobs.pool.RetryStats(); !retries.Empty() {
			fmt.Fprintf(os.Stderr, "    remote cache requests: %s\n", retries)
		}
	}
	if casBlobs.cache == nil {
		return
	}
	cacheStats := casBlobs.cache.Stats()
	if cacheStats.Hits == 0 && cacheStats.Fetches == 0 && cacheStats.Fallbacks == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "    remote cache blobs: %d from local cache (%s), %d fetched (%s), %d deduplicated, %d evicted\n",
		cacheStats.Hits, bytesize.Format(cacheStats.BytesFromCache),
		cacheStats.Fetches, bytesize.Format(cacheStats.BytesFetched),
		cacheStats.Deduped, cacheStats.Evicted)
	if cacheStats.DiskDisabled {
		fmt.Fprintf(os.Stderr, "    remote cache blobs: local caching was disabled (see the warning above)\n")
	}
}

// stringSliceFlag implements flag.Value for collecting multiple string values
type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf("%v", []string(*s))
}

func (s *stringSliceFlag) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func credentialHelperPath() string {
	// Registry auth uses IMG_CREDENTIAL_HELPER_OCI_REGISTRY; this path is for
	// the remote cache / REAPI gRPC connection, so it honors the remote-cache
	// scoped helper before the generic one.
	if credentialHelper := registry.RemoteCacheCredentialHelper(); credentialHelper != "" {
		return credentialHelper
	}
	// If no credential helper is configured, look for one in the workspace.
	// This is useful for local development.
	workingDirectory := os.Getenv("BUILD_WORKSPACE_DIRECTORY")
	defaultPathHelper, err := exec.LookPath(filepath.FromSlash(path.Join(workingDirectory, "tools", "credential-helper")))
	if err == nil && defaultPathHelper != "" {
		return defaultPathHelper
	}
	return ""
}

func credentialHelperInstance() credential.Helper {
	credPath := credentialHelperPath()
	if credPath != "" {
		return credential.New(credPath, nil)
	}
	return credential.NopHelper()
}

// configureBuilderFromEnv points the VFS builder at the blob sources described
// by the environment: the Bazel disk cache and, when needed, the remote CAS.
// The settings a deploy manifest recorded are applied to that environment first
// (see [applyToolSettings]), so a launcher run outside `bazel run` finds its
// remote cache here too.
//
// CAS reads go through a local blob cache (see casBlobCacheFromEnv). Both it and
// the connection pool behind it are returned so the caller can report their
// statistics and close them; the result is nil when no CAS is configured.
//
// The builder is returned configured as far as it got even when an error is
// reported, so that a caller treating the failure as a warning (the persistent
// worker does, because the remote cache is not needed for every request) is
// left with a usable builder rather than nil.
func configureBuilderFromEnv(ctx context.Context, builder *deployvfs.Builder, needsCAS bool, jobs int) (*deployvfs.Builder, *casSources, error) {
	diskCachePath := os.Getenv("IMG_DISK_CACHE")
	if diskCachePath != "" {
		builder = builder.WithDiskCache(diskCachePath)
	}

	if !needsCAS {
		return builder, nil, nil
	}
	sources, err := casSourcesFromEnv(ctx, jobs)
	if err != nil {
		return builder, nil, err
	}
	if sources == nil {
		return builder, nil, nil
	}
	return builder.WithCASReader(sources.reader()), sources, nil
}

// casSourcesFromEnv opens the connection pool to the remote CAS named by the
// environment, with the local blob cache in front of it. It returns nil when no
// remote cache is configured.
func casSourcesFromEnv(ctx context.Context, jobs int) (*casSources, error) {
	reapiEndpoint := os.Getenv(envREAPIEndpoint)
	if reapiEndpoint == "" {
		return nil, nil
	}

	reapiInstanceName := os.Getenv(envREAPIInstanceName)
	credHelper := credentialHelperInstance()
	// A single gRPC connection multiplexes all CAS reads onto one TCP
	// connection, which bottlenecks bulk downloads on high-latency
	// links. Optionally open a pool of connections and round-robin
	// reads across them (cf. Bazel's --remote_max_connections).
	numConns := reapiMaxConnections(jobs)
	members := make([]*cas.CAS, 0, numConns)
	requestMetadata, _ := protohelper.RequestMetadataFromContext(ctx)
	for range numConns {
		grpcConn, err := protohelper.ClientWithRequestMetadata(reapiEndpoint, credHelper, requestMetadata)
		if err != nil {
			return nil, fmt.Errorf("creating gRPC client for REAPI: %w", err)
		}
		member, err := cas.New(grpcConn, cas.WithInstanceName(reapiInstanceName))
		if err != nil {
			return nil, fmt.Errorf("creating CAS client: %w", err)
		}
		members = append(members, member)
	}
	pool := cas.NewPool(members)

	blobCache, err := casBlobCacheFromEnv(pool)
	if err != nil {
		// Caching is an optimization: read straight from the remote cache instead.
		fmt.Fprintf(os.Stderr, "WARNING: not caching remote cache blobs locally: %v\n", err)
		return &casSources{pool: pool}, nil
	}
	return &casSources{pool: pool, cache: blobCache}, nil
}

// OpenCASFromEnv opens the remote CAS named by the environment (IMG_REAPI_ENDPOINT
// and the related variables, as `image_push` and `image_load` set them), with the
// local blob cache in front of it, for tools other than deploy that read blobs by
// digest. The reader is nil when no remote cache is configured. The caller closes
// the returned closer.
func OpenCASFromEnv(ctx context.Context, jobs int) (deployvfs.CASReader, io.Closer, error) {
	sources, err := casSourcesFromEnv(ctx, jobs)
	if err != nil {
		return nil, nil, err
	}
	if sources == nil {
		return nil, nopCloser{}, nil
	}
	return sources.reader(), sources, nil
}

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

// DiskCachePathFromEnv is the Bazel disk cache (IMG_DISK_CACHE), or "".
func DiskCachePathFromEnv() string { return os.Getenv("IMG_DISK_CACHE") }

// casSources is what the remote cache configuration produced: the pool of
// connections to it, and the local blob cache in front of them (nil when
// caching is off).
type casSources struct {
	pool  *cas.Pool
	cache *cas.CachingReader
}

// reader is the blob source the VFS reads from: the local blob cache when there
// is one, the connection pool itself otherwise.
func (s *casSources) reader() deployvfs.CASReader {
	if s == nil {
		return nil
	}
	if s.cache == nil {
		return s.pool
	}
	return s.cache
}

// Close releases the local blob cache. It is safe to call on a nil *casSources,
// which is what a deploy without a remote cache gets.
func (s *casSources) Close() error {
	if s == nil || s.cache == nil {
		return nil
	}
	return s.cache.Close()
}

// Environment variables naming the remote cache that layer blobs are read from
// under the lazy push strategy, and the registry auth file. They are also
// recorded in the deploy manifest (see [api.ToolSettings]).
const (
	// envREAPIEndpoint is the remote cache / REAPI endpoint.
	envREAPIEndpoint = "IMG_REAPI_ENDPOINT"
	// envREAPIInstanceName is the REAPI instance name used for CAS requests.
	envREAPIInstanceName = "IMG_REAPI_INSTANCE_NAME"
	// envRegistryAuthFile is the Docker/Podman config file registry credentials
	// are read from. It is go-containerregistry's, not ours, so it carries no
	// IMG_ prefix.
	envRegistryAuthFile = "REGISTRY_AUTH_FILE"
)

// Environment variables configuring the local cache of blobs read from the
// remote CAS.
const (
	// envCASCache turns the local blob cache off when set to 0/false/off/no.
	envCASCache = "IMG_CAS_CACHE"
	// envCASCacheDir overrides the cache directory. Defaults to IMG_DISK_CACHE
	// (sharing Bazel's disk cache) and, failing that, to a directory under the
	// user's cache directory.
	envCASCacheDir = "IMG_CAS_CACHE_DIR"
	// envCASCacheMaxSize limits the cached bytes, evicting the least recently
	// used blobs beyond that. Accepts a plain byte count or a KiB/MiB/GiB suffix.
	envCASCacheMaxSize = "IMG_CAS_CACHE_MAX_SIZE"
	// envCASCacheBufferSize is how much of a blob is written to disk before
	// readers can consume it.
	envCASCacheBufferSize = "IMG_CAS_CACHE_BUFFER_SIZE"
)

// casCacheConfig is how the local cache of remote-CAS blobs is configured.
type casCacheConfig struct {
	enabled    bool
	dir        string // empty: let the cache pick its default directory
	maxSize    int64  // 0: unlimited
	bufferSize int
}

// casCacheConfigFromEnv reads the local blob cache configuration from the
// environment.
func casCacheConfigFromEnv() casCacheConfig {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envCASCache))) {
	case "0", "false", "off", "no":
		return casCacheConfig{}
	}
	config := casCacheConfig{enabled: true, bufferSize: cas.DefaultCacheBufferSize}

	// A directory the user names -- their own, or Bazel's disk cache -- is theirs
	// to manage, so it stays unlimited unless they ask for a limit. The default
	// directory has nobody else looking after it and gets one.
	config.dir = os.Getenv(envCASCacheDir)
	if config.dir == "" {
		config.dir = os.Getenv("IMG_DISK_CACHE")
	}
	if config.dir == "" {
		config.maxSize = cas.DefaultCacheMaxSize
	}
	if size, ok := byteSizeFromEnv(envCASCacheMaxSize, config.maxSize); ok {
		config.maxSize = size
	}
	if size, ok := byteSizeFromEnv(envCASCacheBufferSize, int64(config.bufferSize)); ok {
		config.bufferSize = int(size)
	}
	return config
}

// casBlobCacheFromEnv wraps upstream in a local blob cache, which deduplicates
// concurrent reads of one blob and keeps what it fetched on disk for later runs.
// It returns nil if the cache is disabled.
func casBlobCacheFromEnv(upstream cas.BlobSource) (*cas.CachingReader, error) {
	config := casCacheConfigFromEnv()
	if !config.enabled {
		return nil, nil
	}
	return cas.NewCachingReader(upstream,
		cas.WithCacheDir(config.dir),
		cas.WithCacheMaxSize(config.maxSize),
		cas.WithCacheBufferSize(config.bufferSize),
	)
}

// byteSizeFromEnv reads a byte count from an environment variable, warning and
// falling back to fallback if it cannot be parsed.
func byteSizeFromEnv(name string, fallback int64) (int64, bool) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, false
	}
	size, err := bytesize.Parse(raw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "WARNING: ignoring invalid %s=%q: %v, using %d\n", name, raw, err, fallback)
		return 0, false
	}
	return size, true
}

// reapiMaxConnections returns the size of the gRPC connection pool used to read
// blobs from the remote CAS. It defaults to jobs (the number of parallel push
// operations, i.e. the maximum number of concurrent reads in flight), which can
// be overridden with IMG_REAPI_MAX_CONNECTIONS. Values below 1 or unparseable
// values fall back to the default with a warning.
func reapiMaxConnections(jobs int) int {
	if jobs < 1 {
		jobs = 1
	}
	raw := os.Getenv("IMG_REAPI_MAX_CONNECTIONS")
	if raw == "" {
		return jobs
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		fmt.Fprintf(os.Stderr, "WARNING: ignoring invalid IMG_REAPI_MAX_CONNECTIONS=%q, using %d\n", raw, jobs)
		return jobs
	}
	return n
}

// defaultDeployJobs is the default push parallelism for `img deploy`. Like
// `crane copy`, it defaults to GOMAXPROCS (the host CPU count) to maximize
// throughput. The shared registry defaults still use registryopts.DefaultJobs
// (4) when driven without an explicit --jobs; `img deploy` overrides that here.
func defaultDeployJobs() int {
	return runtime.GOMAXPROCS(0)
}

func extractJobsFlag(args []string) int {
	for i := 0; i < len(args); i++ {
		key, value, hasValue := strings.Cut(args[i], "=")
		if key == "--jobs" {
			if !hasValue && i+1 < len(args) {
				value = args[i+1]
			}
			var j int
			if _, err := fmt.Sscanf(value, "%d", &j); err == nil && j > 0 {
				return j
			}
		}
	}
	return defaultDeployJobs()
}

// extractSinkFlag pre-scans args for --sink so DeployProcess can decide whether
// a global oci-tar/docker-save sink must force one-shot mode before the normal
// flag set is parsed.
func extractSinkFlag(args []string) string {
	return extractFlag(args, "--sink")
}

// extractProgressFlag pre-scans args for --progress, which the persistent
// worker needs before (and instead of) the one-shot flag set is parsed.
func extractProgressFlag(args []string) string {
	return extractFlag(args, "--progress")
}

// extractFlag returns the value of the given `--flag=value` / `--flag value`
// argument, or the empty string if it is not present.
func extractFlag(args []string, flag string) string {
	for i := 0; i < len(args); i++ {
		key, value, hasValue := strings.Cut(args[i], "=")
		if key == flag {
			if !hasValue && i+1 < len(args) {
				value = args[i+1]
			}
			return value
		}
	}
	return ""
}

// applyProgressMode selects how the deploy reports progress on stderr. An empty
// value auto-detects: interactive progress bars when stderr is a terminal,
// crane-style log lines otherwise. Progress bars can't work in the persistent
// worker - requests are multiplexed onto one stderr (the Bazel worker log) - so
// they degrade to log lines there.
func applyProgressMode(value string, isPersistentWorker bool) error {
	mode, err := progress.ParseMode(value)
	if err != nil {
		return err
	}
	if mode == progress.ModeAuto {
		mode = progress.AutoMode(progress.ModeLog)
	}
	if isPersistentWorker && mode == progress.ModeBar {
		mode = progress.ModeLog
	}
	progress.SetMode(mode)
	return nil
}

// deployToSink builds the requested sink, routes every operation into it, and
// prints the resulting image references. It performs no registry/daemon network
// I/O for the destination.
func deployToSink(ctx context.Context, spec string, vfs *deployvfs.VFS, casBlobs *casSources, pushOps []api.IndexedPushDeployOperation, loadOps []api.IndexedLoadDeployOperation, tagOps []api.IndexedRegistryTagDeployOperation, settings api.DeploySettings, opts DeployOptions) error {
	kind, path, err := parseSink(spec)
	if err != nil {
		return err
	}
	s, err := newSink(kind, path)
	if err != nil {
		return fmt.Errorf("creating sink: %w", err)
	}
	refs, err := routeToSink(ctx, s, vfs, pushOps, loadOps, tagOps, sinkRouteOptions{
		overrideRegistry:   opts.OverrideRegistry,
		overrideRepository: opts.OverrideRepository,
		additionalTags:     opts.AdditionalTags,
	})
	if err != nil {
		s.Close()
		return err
	}
	// Sign into the sink before Close: the signature artifacts are captured as
	// referrer manifests of their subjects, and the distribution sinks only
	// generate their referrers/ listings from the on-disk manifests at Close.
	if err := signIntoSink(ctx, s, pushOps, settings, signOptions{
		settingFiles:       opts.SignSettingFiles,
		defaultSetting:     opts.DefaultSignSetting,
		force:              opts.SignForce,
		targetOverride:     opts.SignTargets,
		overrideRegistry:   opts.OverrideRegistry,
		overrideRepository: opts.OverrideRepository,
		artifacts:          vfs,
	}); err != nil {
		s.Close()
		return err
	}
	if err := s.Close(); err != nil {
		return fmt.Errorf("finalizing sink: %w", err)
	}
	printBlobStats(vfs, casBlobs)
	// Every reference a sink reports is a tag: a sink captures no digest
	// references of its own (see routeToSink).
	opts.Print.printRefs(os.Stdout, printKindTag, refs)
	return nil
}
