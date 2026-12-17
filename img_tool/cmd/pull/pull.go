package pull

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/blobstore"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/gateway"
	imgreferrers "github.com/bazel-contrib/rules_img/img_tool/pkg/referrers"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/transport/cachedblob"
	"github.com/containerd/platforms"
	"github.com/google/go-containerregistry/pkg/name"
	registryv1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func PullProcess(ctx context.Context, args []string) {
	var reference string
	var repository string
	var outputDir string
	var registries stringSliceFlag
	var requestedPlatforms stringSliceFlag
	var referrers stringSliceFlag
	var referrerArtifactTypes stringSliceFlag
	var discoveredReferrersPath string
	var layerHandling string
	var concurrency int
	var airgapped bool

	flagSet := flag.NewFlagSet("pull", flag.ExitOnError)
	flagSet.Usage = func() {
		fmt.Fprintf(flagSet.Output(), "Downloads an image from a container registry.\n\n")
		fmt.Fprintf(flagSet.Output(), "Usage: img pull [OPTIONS]\n")
		flagSet.PrintDefaults()
		examples := []string{
			"img pull --reference sha256:abc123... --repository myapp --output ./outdir",
			"img pull --reference sha256:abc123... --repository myapp --registry docker.io",
			"img pull --reference sha256:abc123... --repository myapp --platform linux/amd64",
		}
		fmt.Fprintf(flagSet.Output(), "\nExamples:\n")
		for _, example := range examples {
			fmt.Fprintf(flagSet.Output(), "  $ %s\n", example)
		}
	}

	flagSet.StringVar(&reference, "reference", "", "The reference of the image to download (required)")
	flagSet.StringVar(&repository, "repository", "", "Repository name of the image (required)")
	flagSet.StringVar(&outputDir, "output", ".", "Output directory to save the downloaded image to")
	flagSet.Var(&registries, "registry", "Registry to use (can be specified multiple times, defaults to docker.io)")
	flagSet.Var(&requestedPlatforms, "platform", "Platform to download from an image index as os/arch[/variant] (can be specified multiple times, defaults to all platforms)")
	flagSet.Var(&referrers, "referrer", "Digest of a referrer manifest to download along with its config and layers, regardless of --layer-handling (can be specified multiple times)")
	flagSet.Var(&referrerArtifactTypes, "referrer-artifact-type", "Discover the referrers of this artifact type (* for referrers of any type, cosign:sig / cosign:att for cosign's tag-scheme signatures / attestations, or buildkit:attestation for the BuildKit attestation manifests the root index lists) of the root and of every downloaded child manifest, and download them like --referrer (can be specified multiple times)")
	flagSet.StringVar(&discoveredReferrersPath, "discovered-referrers", "", "Path to write the discovered referrers to, as JSON mapping each manifest digest to an object of artifact type to referrer digests")
	flagSet.StringVar(&layerHandling, "layer-handling", "shallow", "Method used for handling layer data. \"eager\" causes layer data to be materialized.")
	flagSet.IntVar(&concurrency, "j", 10, "Number of concurrent download workers")
	flagSet.BoolVar(&airgapped, "airgapped", false, "Enable airgapped mode (only use local cached blobs, no network access)")

	if err := flagSet.Parse(args); err != nil {
		flagSet.Usage()
		os.Exit(1)
	}

	if reference == "" {
		fmt.Fprintf(os.Stderr, "Error: --reference is required\n")
		flagSet.Usage()
		os.Exit(1)
	}
	if repository == "" {
		fmt.Fprintf(os.Stderr, "Error: --repository is required\n")
		flagSet.Usage()
		os.Exit(1)
	}
	if outputDir == "" {
		fmt.Fprintf(os.Stderr, "Error: --output must be a valid path\n")
		flagSet.Usage()
		os.Exit(1)
	}

	platformFilters, err := parsePlatforms(requestedPlatforms)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		flagSet.Usage()
		os.Exit(1)
	}

	// Initialize blob store
	store := blobstore.New(filepath.Join(outputDir, "blobs"))
	if err := store.Init(); err != nil {
		fmt.Fprintf(os.Stderr, "Error initializing blob store: %v\n", err)
		os.Exit(1)
	}
	// Create a custom HTTP client with cached blob transport. When a registry
	// gateway is configured (IMG_REGISTRY_PULL_GATEWAY / IMG_REGISTRY_GATEWAY),
	// cache misses are routed through it.
	gatewayBase, err := gateway.WrapTransport(registryopts.BaseTransport(), gateway.ModePull)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error configuring registry gateway: %v\n", err)
		os.Exit(1)
	}
	transport := cachedblob.NewTransport(outputDir, registryopts.WrapRetryAfter(registryopts.WrapConcurrency(gatewayBase, registryopts.RoleSource)), cachedblob.WithAirgapped(airgapped))

	// Default to docker.io if no registries specified
	if len(registries) == 0 {
		registries = []string{"docker.io"}
	}

	var digest string
	if strings.HasPrefix(reference, "sha256:") {
		digest = reference
	}

	// Try each registry until success
	var lastErr error
	for _, registry := range registries {
		discovery := referrerDiscovery{artifactTypes: referrerArtifactTypes, outputPath: discoveredReferrersPath}
		err := pullFromRegistry(ctx, registry, repository, reference, digest, store, transport, layerHandling, concurrency, platformFilters, referrers, discovery)
		lastErr = err
		if err == nil {
			return
		}
		fmt.Fprintf(os.Stderr, "Failed to download from %s: %v\n", registry, err)
	}

	fmt.Fprintf(os.Stderr, "Error: Failed to download blob from all registries: %v\n", lastErr)
	os.Exit(1)
}

type downloadJob struct {
	layer registryv1.Layer
	store *blobstore.Store
}

type workerPool struct {
	jobs    chan downloadJob
	results chan error
	wg      *sync.WaitGroup
	ctx     context.Context
}

func newWorkerPool(ctx context.Context, numWorkers int) *workerPool {
	return &workerPool{
		jobs:    make(chan downloadJob, numWorkers*2),
		results: make(chan error, numWorkers*2),
		wg:      &sync.WaitGroup{},
		ctx:     ctx,
	}
}

func (wp *workerPool) start(numWorkers int) {
	for i := 0; i < numWorkers; i++ {
		wp.wg.Add(1)
		go wp.worker()
	}
}

func (wp *workerPool) worker() {
	defer wp.wg.Done()
	for job := range wp.jobs {
		select {
		case <-wp.ctx.Done():
			wp.results <- wp.ctx.Err()
			return
		default:
			err := downloadLayer(job.layer, job.store)
			wp.results <- err
		}
	}
}

func (wp *workerPool) submit(job downloadJob) {
	wp.jobs <- job
}

func (wp *workerPool) close() {
	close(wp.jobs)
}

func (wp *workerPool) wait() {
	wp.wg.Wait()
	close(wp.results)
}

// referrerDiscovery configures the discovery of referrers by artifact type.
type referrerDiscovery struct {
	artifactTypes []string
	outputPath    string
}

func pullFromRegistry(ctx context.Context, registry, repository, tag, digest string, store *blobstore.Store, transport http.RoundTripper, layerHandling string, concurrency int, platformFilters []platformFilter, referrers []string, discovery referrerDiscovery) error {
	desc, err := downloadManifest(registry, repository, tag, digest, store, transport)
	if err != nil {
		return fmt.Errorf("downloading manifest: %w", err)
	}
	// The manifests whose referrers are discovered: the root and the children
	// that are downloaded (a platform filter keeps cutting requests).
	subjects := []string{desc.Descriptor.Digest.String()}
	// The root index, whose entries name the BuildKit attestations of its children.
	var rootIndex []byte
	var candidates []layerTransfer
	if desc.Descriptor.MediaType.IsImage() {
		image, err := desc.Image()
		if err != nil {
			return fmt.Errorf("getting image from descriptor: %w", err)
		}
		candidates, err = downloadImage(image, store)
		if err != nil {
			return fmt.Errorf("downloading image: %w", err)
		}
	} else if desc.Descriptor.MediaType.IsIndex() {
		index, err := desc.ImageIndex()
		if err != nil {
			return fmt.Errorf("getting index from descriptor: %w", err)
		}
		candidates, err = downloadIndex(ctx, index, store, concurrency, platformFilters)
		if err != nil {
			return fmt.Errorf("downloading index: %w", err)
		}
		indexManifest, err := index.IndexManifest()
		if err != nil {
			return fmt.Errorf("getting index manifest: %w", err)
		}
		for _, child := range filterManifests(indexManifest.Manifests, platformFilters) {
			subjects = append(subjects, child.Digest.String())
		}
		rootIndex = desc.Manifest
	} else {
		return fmt.Errorf("unsupported media type: %s", desc.Descriptor.MediaType)
	}
	referrers, err = discoverReferrers(ctx, registry, repository, subjects, rootIndex, referrers, discovery, transport)
	if err != nil {
		return fmt.Errorf("discovering referrers: %w", err)
	}

	// Referrers are read during the build (an SBOM, a signature), so their
	// blobs are fetched whatever the layer handling of the image itself is.
	referrerLayers, err := downloadReferrers(registry, repository, referrers, store, transport)
	if err != nil {
		return fmt.Errorf("downloading referrers: %w", err)
	}
	layers := referrerLayers
	if layerHandling == "eager" {
		layers = append(eagerLayers(candidates), referrerLayers...)
	}
	if len(layers) == 0 {
		return nil
	}

	pool := newWorkerPool(ctx, concurrency)
	pool.start(concurrency)

	var errors []error
	var errorsMu sync.Mutex
	var resultsWg sync.WaitGroup
	resultsWg.Add(1)

	go func() {
		defer resultsWg.Done()
		for err := range pool.results {
			if err != nil {
				errorsMu.Lock()
				errors = append(errors, err)
				errorsMu.Unlock()
			}
		}
	}()

	for _, layer := range layers {
		pool.submit(downloadJob{layer: layer, store: store})
	}

	pool.close()
	pool.wait()
	resultsWg.Wait()

	if len(errors) > 0 {
		return fmt.Errorf("failed to download %d layers: %v", len(errors), errors[0])
	}
	return nil
}

type layerTransfer struct {
	layer  registryv1.Layer
	digest registryv1.Hash
	size   int64 // Zero means keep every occurrence of this digest.
}

func newLayerTransfer(layer registryv1.Layer, d registryv1.Descriptor, config registryv1.Hash) layerTransfer {
	c := layerTransfer{layer: layer, digest: d.Digest}
	if d.Digest.Algorithm == "sha256" && len(d.Digest.Hex) == 2*sha256.Size && d.Digest != config &&
		d.MediaType.IsLayer() && len(d.URLs) == 0 && d.Data == nil && d.Size > 0 {
		c.size = d.Size
	}
	return c
}

// Deduplicate registry transfers, never manifest entries. Inspect every occurrence
// before scheduling: a later exception or size conflict rules out the whole digest.
func eagerLayers(candidates []layerTransfer) []registryv1.Layer {
	sizes := make(map[registryv1.Hash]int64, len(candidates))
	for _, c := range candidates {
		if size, seen := sizes[c.digest]; !seen {
			sizes[c.digest] = c.size
		} else if size != c.size {
			sizes[c.digest] = 0
		}
	}
	layers := make([]registryv1.Layer, 0, len(candidates))
	for _, c := range candidates {
		size, pending := sizes[c.digest]
		if !pending {
			continue
		}
		layers = append(layers, c.layer)
		if size > 0 {
			delete(sizes, c.digest)
		}
	}
	return layers
}

type manifestJob struct {
	index registryv1.ImageIndex
	desc  registryv1.Descriptor
	store *blobstore.Store
	i     int
}

type manifestResult struct {
	layers []layerTransfer
	err    error
}

// platformFilter matches index children against one "os/arch[/variant]" spec. A spec that
// names no variant matches every variant of that os/architecture, so adding a filter never
// changes which child a build ends up selecting - it only drops platforms that were not
// asked for. This mirrors img/private/platforms/matching.bzl, which has to make the same
// decision for the children this tool did not prefetch.
type platformFilter struct {
	platform   ocispec.Platform
	anyVariant bool
}

func (f platformFilter) match(candidate ocispec.Platform) bool {
	candidate = platforms.Normalize(candidate)
	if candidate.OS != f.platform.OS || candidate.Architecture != f.platform.Architecture {
		return false
	}
	return f.anyVariant || candidate.Variant == f.platform.Variant
}

// parsePlatforms turns "os/arch[/variant]" specs into filters. An empty list means
// "no filter": every child of an index is downloaded.
func parsePlatforms(specs []string) ([]platformFilter, error) {
	filters := make([]platformFilter, 0, len(specs))
	for _, spec := range specs {
		platform, err := platforms.Parse(spec)
		if err != nil {
			return nil, fmt.Errorf("parsing platform %q: %w", spec, err)
		}
		filters = append(filters, platformFilter{
			platform: platforms.Normalize(platform),
			// No compatibility vector is applied either way: asking for linux/amd64
			// must not match linux/386.
			anyVariant: strings.Count(spec, "/") < 2,
		})
	}
	return filters, nil
}

// filterManifests keeps the index children matching any of the filters. Children without
// platform information (and attestation manifests, which declare unknown/unknown) cannot
// match, so they are dropped as soon as a filter is set.
func filterManifests(descriptors []registryv1.Descriptor, filters []platformFilter) []registryv1.Descriptor {
	if len(filters) == 0 {
		return descriptors
	}
	filtered := make([]registryv1.Descriptor, 0, len(descriptors))
	for _, desc := range descriptors {
		if desc.Platform == nil {
			continue
		}
		candidate := ocispec.Platform{
			OS:           desc.Platform.OS,
			Architecture: desc.Platform.Architecture,
			Variant:      desc.Platform.Variant,
		}
		for _, filter := range filters {
			if filter.match(candidate) {
				filtered = append(filtered, desc)
				break
			}
		}
	}
	return filtered
}

func downloadIndex(ctx context.Context, index registryv1.ImageIndex, store *blobstore.Store, concurrency int, platformFilters []platformFilter) ([]layerTransfer, error) {
	indexManifest, err := index.IndexManifest()
	if err != nil {
		return nil, fmt.Errorf("getting index manifest: %w", err)
	}
	descriptors := filterManifests(indexManifest.Manifests, platformFilters)

	jobs := make(chan manifestJob, len(descriptors))
	results := make(chan manifestResult, len(descriptors))

	numWorkers := concurrency
	if numWorkers > len(descriptors) {
		numWorkers = len(descriptors)
	}

	var wg sync.WaitGroup
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				select {
				case <-ctx.Done():
					results <- manifestResult{err: ctx.Err()}
					return
				default:
					layers, err := processManifest(job.index, job.desc, job.store, job.i)
					results <- manifestResult{layers: layers, err: err}
				}
			}
		}()
	}

	for i, desc := range descriptors {
		jobs <- manifestJob{index: index, desc: desc, store: store, i: i}
	}
	close(jobs)

	go func() {
		wg.Wait()
		close(results)
	}()

	var allLayers []layerTransfer
	for result := range results {
		if result.err != nil {
			return nil, result.err
		}
		allLayers = append(allLayers, result.layers...)
	}

	return allLayers, nil
}

func processManifest(index registryv1.ImageIndex, desc registryv1.Descriptor, store *blobstore.Store, i int) ([]layerTransfer, error) {
	image, err := index.Image(desc.Digest)
	if err != nil {
		return nil, fmt.Errorf("getting image %d from index: %w", i, err)
	}

	manifestBytes, err := image.RawManifest()
	if err != nil {
		return nil, fmt.Errorf("getting image %d from index: %w", i, err)
	}

	// Store manifest blob using the digest
	digestStr := desc.Digest.String()
	if err := store.WriteSmallWithDigest(digestStr, manifestBytes); err != nil {
		return nil, fmt.Errorf("writing image manifest %d: %w", i, err)
	}

	imageLayers, err := downloadImage(image, store)
	if err != nil {
		return nil, fmt.Errorf("downloading image %d: %w", i, err)
	}
	return imageLayers, nil
}

func downloadImage(image registryv1.Image, store *blobstore.Store) ([]layerTransfer, error) {
	// download the config
	configHash, err := image.ConfigName()
	if err != nil {
		return nil, fmt.Errorf("getting config digest: %w", err)
	}

	rawConfig, err := image.RawConfigFile()
	if err != nil {
		return nil, fmt.Errorf("getting config file: %w", err)
	}

	// Store config blob using the digest
	digestStr := configHash.String()
	if err := store.WriteSmallWithDigest(digestStr, rawConfig); err != nil {
		return nil, fmt.Errorf("writing config file: %w", err)
	}

	// Mirror the remote image's Layers method, retaining each descriptor.
	// Looking up metadata by digest alone would see only the first match.
	manifest, err := image.Manifest()
	if err != nil {
		return nil, err
	}
	layers := make([]layerTransfer, 0, len(manifest.Layers))
	for _, d := range manifest.Layers {
		layer, err := image.LayerByDigest(d.Digest)
		if err != nil {
			return nil, err
		}
		layers = append(layers, newLayerTransfer(layer, d, manifest.Config.Digest))
	}
	return layers, nil
}

// downloadReferrers stores each referrer manifest and its config, and returns
// its layers. The empty JSON blob (the config of most artifacts, and the only
// layer of an artifact without content) is written locally instead of being
// fetched: its content is known, and not every registry serves it.
// The manifests are not validated here: the repository rule checks that each
// one refers to the pulled image, with an error that names the attribute.
func downloadReferrers(registry, repository string, digests []string, store *blobstore.Store, transport http.RoundTripper) ([]registryv1.Layer, error) {
	if len(digests) == 0 {
		return nil, nil
	}
	repo, err := name.NewRepository(fmt.Sprintf("%s/%s", registry, repository), registryopts.NameOptions()...)
	if err != nil {
		return nil, fmt.Errorf("creating repository reference: %w", err)
	}
	var layers []registryv1.Layer
	for _, referrer := range digests {
		desc, err := downloadManifest(registry, repository, "", referrer, store, transport)
		if err != nil {
			return nil, fmt.Errorf("referrer %s: %w", referrer, err)
		}
		if !desc.Descriptor.MediaType.IsImage() {
			continue
		}
		var manifest registryv1.Manifest
		if err := json.Unmarshal(desc.Manifest, &manifest); err != nil {
			return nil, fmt.Errorf("parsing referrer %s: %w", referrer, err)
		}
		for _, blob := range append([]registryv1.Descriptor{manifest.Config}, manifest.Layers...) {
			if blob.Digest.String() == emptyJSONDigest {
				if err := store.WriteSmallWithDigest(emptyJSONDigest, []byte("{}")); err != nil {
					return nil, err
				}
				continue
			}
			layer, err := remote.Layer(repo.Digest(blob.Digest.String()), registryopts.Default().WithTransport(transport).Remote()...)
			if err != nil {
				return nil, fmt.Errorf("referrer %s blob %s: %w", referrer, blob.Digest, err)
			}
			layers = append(layers, layer)
		}
	}
	return layers, nil
}

// discoverReferrers lists the referrers of the requested artifact types for
// every subject, writes them to the discovery output, and returns them merged
// into the explicitly requested referrers. rootIndex (raw, if the root is an
// index) lists the BuildKit attestations of the subjects.
func discoverReferrers(ctx context.Context, registry, repository string, subjects []string, rootIndex []byte, referrers []string, discovery referrerDiscovery, transport http.RoundTripper) ([]string, error) {
	if len(discovery.artifactTypes) == 0 && discovery.outputPath == "" {
		return referrers, nil
	}
	repo, err := name.NewRepository(fmt.Sprintf("%s/%s", registry, repository), registryopts.NameOptions()...)
	if err != nil {
		return nil, fmt.Errorf("creating repository reference: %w", err)
	}
	discovered := map[string]map[string][]string{}
	merged := slices.Clone(referrers)
	for _, subject := range subjects {
		options := ReferrersOptions(transport)
		options.Index = rootIndex
		found, err := imgreferrers.Discover(ctx, repo, subject, discovery.artifactTypes, options)
		if err != nil {
			return nil, err
		}
		discovered[subject] = found
		for _, referrer := range imgreferrers.Flatten(found) {
			if !slices.Contains(merged, referrer) {
				merged = append(merged, referrer)
			}
		}
	}
	if discovery.outputPath != "" {
		data, err := json.Marshal(discovered)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(discovery.outputPath, data, 0o644); err != nil {
			return nil, fmt.Errorf("writing discovered referrers: %w", err)
		}
	}
	return merged, nil
}

// ReferrersOptions returns the options for listing referrers over transport,
// with the same credentials as every other registry operation of the img tool.
func ReferrersOptions(transport http.RoundTripper) imgreferrers.Options {
	return registryopts.Referrers(transport)
}

// emptyJSONDigest is the digest of the blob "{}", see
// https://github.com/opencontainers/image-spec/blob/main/manifest.md#guidance-for-an-empty-descriptor.
const emptyJSONDigest = "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"

func downloadLayer(layer registryv1.Layer, store *blobstore.Store) error {
	digest, err := layer.Digest()
	if err != nil {
		return fmt.Errorf("getting layer digest: %w", err)
	}

	// Get the compressed layer reader
	rc, err := layer.Compressed()
	if err != nil {
		return fmt.Errorf("getting compressed layer: %w", err)
	}
	defer rc.Close()

	// Store the layer using WriteLarge since layers can be big
	digestStr := digest.String()
	if err := store.WriteLarge(digestStr, rc); err != nil {
		return fmt.Errorf("writing layer %s: %w", digestStr, err)
	}

	return nil
}

func downloadManifest(registry, repository, tag, digest string, store *blobstore.Store, transport http.RoundTripper) (*remote.Descriptor, error) {
	var ref name.Reference
	if len(digest) > 0 {
		var err error
		ref, err = name.NewDigest(fmt.Sprintf("%s/%s@%s", registry, repository, digest), registryopts.NameOptions()...)
		if err != nil {
			return nil, fmt.Errorf("creating manifest reference with digest: %w", err)
		}
	} else {
		var err error
		ref, err = name.NewTag(fmt.Sprintf("%s/%s:%s", registry, repository, tag), registryopts.NameOptions()...)
		if err != nil {
			return nil, fmt.Errorf("creating manifest reference: %w", err)
		}
	}

	// Use the custom client for remote operations
	desc, err := remote.Get(ref, registryopts.Default().WithTransport(transport).Remote()...)
	if err != nil {
		return nil, fmt.Errorf("getting manifest: %w", err)
	}

	if len(digest) == 0 {
		digest = desc.Descriptor.Digest.String()
		fmt.Fprintf(os.Stderr, "Missing valid image digest. Observed the following digest when pulling manifest for %s:\n    %s\n", ref.String(), digest)
		return nil, fmt.Errorf("missing valid digest, please specify the digest explicitly")
	}

	if fmt.Sprintf("sha256:%x", sha256.Sum256(desc.Manifest)) != digest {
		return nil, fmt.Errorf("manifest digest mismatch: expected %s, got sha256:%x", digest, sha256.Sum256(desc.Manifest))
	}

	// Store the manifest in the blob store
	if err := store.WriteSmallWithDigest(digest, desc.Manifest); err != nil {
		return nil, fmt.Errorf("writing manifest to blob store: %w", err)
	}

	return desc, nil
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *stringSliceFlag) Set(value string) error {
	*s = append(*s, value)
	return nil
}
