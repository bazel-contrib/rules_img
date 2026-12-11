package pushcmd

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/deployvfs"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/gateway"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/push"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/registryopts"
)

func manifestProcess(ctx context.Context, args []string) {
	var (
		requestFile        string
		ociLayouts         stringSliceFlag
		layerResults       stringSliceFlag
		manifestRepository string
		skipTags           bool
		mode               string
		markerPath         string
		jobs               int
	)

	flagSet := flag.NewFlagSet("push manifest", flag.ContinueOnError)
	flagSet.StringVar(&requestFile, "request-file", "", "Push-only deploy manifest JSON. Required.")
	flagSet.Var(&ociLayouts, "oci-layout", "Path to a (sparse) OCI layout with the manifest(s) + config (can be repeated). Required.")
	flagSet.Var(&layerResults, "layer-result", "Path to a JSON result from `push blob` recording a layer's location for cross-mounting (can be repeated).")
	flagSet.StringVar(&manifestRepository, "manifest-repository", "", "Repository to upload the manifest(s)/index and config to instead of the operation's own repository. Layer blobs are still cross-mounted from where `push blob` put them (this does not change blob mounting).")
	flagSet.BoolVar(&skipTags, "skip-tags", false, "Write each manifest/index by digest only, ignoring the tags recorded in the request file. Use when the tags should not exist until a later `img deploy` writes them.")
	flagSet.StringVar(&mode, "mode", "enabled", "Failure mode: 'best_effort' (log, don't fail build) or 'enabled' (fail build).")
	flagSet.StringVar(&markerPath, "marker", "", "Path to the marker file to write on success. Required.")
	flagSet.IntVar(&jobs, "jobs", registryopts.DefaultJobs, "Maximum number of concurrent requests to the destination registry, and of parallel push operations.")

	if err := flagSet.Parse(args); err != nil {
		os.Exit(1)
	}
	if requestFile == "" || markerPath == "" {
		fmt.Fprintln(os.Stderr, "Error: --request-file and --marker are required")
		os.Exit(1)
	}

	finish(mode, markerPath, nil, pushManifest(ctx, requestFile, []string(ociLayouts), []string(layerResults), manifestRepository, skipTags, jobs))
}

func pushManifest(ctx context.Context, requestFile string, ociLayouts, layerResults []string, manifestRepository string, skipTags bool, jobs int) error {
	// --jobs is the ceiling on requests in flight to the destination registry.
	registryopts.LimitConcurrencyToJobs(jobs)

	raw, err := os.ReadFile(requestFile)
	if err != nil {
		return fmt.Errorf("reading request file %s: %w", requestFile, err)
	}
	var req api.DeployManifest
	if err := json.Unmarshal(raw, &req); err != nil {
		return fmt.Errorf("parsing request file %s: %w", requestFile, err)
	}

	// Route base-image (pull) reads and the manifest push through the configured
	// registry gateway when one is set, with the enforced auth/retry defaults.
	pullOpts, err := registryopts.Pull()
	if err != nil {
		return fmt.Errorf("configuring pull options: %w", err)
	}
	pushTransport, err := registryopts.Transport(gateway.ModePush)
	if err != nil {
		return fmt.Errorf("configuring push options: %w", err)
	}
	pushOpts := registryopts.Default().WithTransport(pushTransport)

	builder := deployvfs.NewBuilder(req).
		WithContainerRegistryOptions(pullOpts.Remote()...).
		WithContext(ctx)
	for _, layout := range ociLayouts {
		builder = builder.WithOCILayout(layout)
	}
	for _, resultPath := range layerResults {
		result, err := readBlobResult(resultPath)
		if err != nil {
			return err
		}
		builder = builder.WithCrossMountSource(result.Digest, api.CrossMountSource{
			Registry:   result.Registry,
			Repository: result.Repository,
		})
	}
	vfs, err := builder.Build()
	if err != nil {
		return fmt.Errorf("building VFS: %w", err)
	}

	pushOps, err := req.PushOperations()
	if err != nil {
		return err
	}
	if len(pushOps) == 0 {
		return fmt.Errorf("no push operations found in request file")
	}
	// Push the manifest(s) by digest only: the tags stay unwritten until a later
	// `img deploy` (or a `content=all` build-time push) writes them, so a build
	// never moves a tag to content that has not been deployed yet. Without tags
	// the uploader pushes the digest reference, so dropping the tags leaves the
	// image fully retrievable by digest.
	if skipTags {
		for i := range pushOps {
			pushOps[i].Tags = nil
		}
	}

	uploaderBuilder := push.NewBuilder(vfs).
		WithJobs(jobs).
		WithRemoteOptions(pushOpts.Remote()...).
		WithReferrerOptions(registryopts.Referrers(pushTransport))
	// Redirect the manifest/index (and the config uploaded alongside it) to the
	// manifest-staging repository when configured. Layer blobs are unaffected: they
	// are cross-mounted from wherever `push blob` put them (recorded via the
	// per-layer cross-mount sources above), not re-uploaded into this repository.
	if manifestRepository != "" {
		uploaderBuilder = uploaderBuilder.WithOverrideRepository(manifestRepository)
	}
	uploader := uploaderBuilder.Build()
	if _, err := uploader.PushAll(ctx, pushOps, req.Settings.PushStrategy); err != nil {
		return fmt.Errorf("pushing manifests: %w", err)
	}
	return nil
}

func readBlobResult(path string) (BlobResult, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return BlobResult{}, fmt.Errorf("reading layer result %s: %w", path, err)
	}
	var result BlobResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return BlobResult{}, fmt.Errorf("parsing layer result %s: %w", path, err)
	}
	if result.Digest == "" || result.Repository == "" {
		return BlobResult{}, fmt.Errorf("layer result %s missing digest/repository", path)
	}
	return result, nil
}
