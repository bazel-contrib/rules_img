package manifest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	specv1 "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/bazel-contrib/rules_img/img_tool/pkg/api"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/kvfile"
	"github.com/bazel-contrib/rules_img/img_tool/pkg/metadata"
)

var (
	operatingSystem           string
	architecture              string
	variant                   string
	requireVariant            bool
	layerFromMetadataArgs     fileList
	configFragment            string
	configMediaType           string
	configTemplates           string
	baseManifest              string
	baseConfig                string
	baseDescriptor            string
	manifestOutput            string
	configOutput              string
	descriptorOutput          string
	digestOutput              string
	user                      string
	env                       stringMap
	envFile                   string
	entrypoint                stringList
	cmd                       stringList
	workingDir                string
	labels                    stringMap
	additionalImageLabelsFile string
	annotations               stringMap
	stopSignal                string
	created                   string
	createdTimestamp          string
	artifactType              string
	subjectDescriptor         string
	sociIndexDescriptor       string
	omitPlatform              bool
	omitMediaType             bool
)

// inheritFromBase is the sentinel value used by the image_manifest rule to
// distinguish a config field that was left untouched (inherit the base image's
// value) from one explicitly set to an empty value (unset the field). It matches
// INHERIT_FROM_BASE in img/private/common/inherit.bzl.
const inheritFromBase = "<inherit from base>"

func ManifestProcess(_ context.Context, args []string) {
	flagSet := flag.NewFlagSet("manifest", flag.ExitOnError)
	flagSet.Usage = func() {
		fmt.Fprintf(flagSet.Output(), "Creates an OCI image config and manifest based on layers and other metadata.\n\n")
		fmt.Fprintf(flagSet.Output(), "Usage: img manifest [--os os] [--architecture arch] [--layer-from-metadata param_file] [--config-fragment config_file] [--base-manifest manifest_file] [--base-config config_file] [--manifest manifest_file] [--config config_file]\n")
		flagSet.PrintDefaults()
		examples := []string{
			"img manifest --os linux --architecture amd64 --layer-from-metadata layer-metadata.json --config-fragment extra-config.json --base-manifest base-manifest.json --base-config base-config.json --manifest manifest.json --config config.json",
		}
		fmt.Fprintf(flagSet.Output(), "\nExamples:\n")
		for _, example := range examples {
			fmt.Fprintf(flagSet.Output(), "  $ %s\n", example)
		}
		os.Exit(1)
	}
	flagSet.StringVar(&operatingSystem, "os", "linux", `The operating system of the image. Defaults to linux.`)
	flagSet.StringVar(&architecture, "architecture", "amd64", `The architecture of the image. Defaults to amd64.`)
	flagSet.StringVar(&variant, "variant", "", `The target platform variant (e.g., v3 for amd64/v3, v8 for arm64/v8). A merged image requires support for both base and target variants. If compatibility is unknown, the base variant is retained.`)
	flagSet.BoolVar(&requireVariant, "require-variant", false, `Use the specified variant as the final variant and fail if it cannot support the base config.`)
	flagSet.Var(&layerFromMetadataArgs, "layer-from-metadata", `Ordered list of layer metadata files that will make up the image, as produced by "img layer --metadata".`)
	flagSet.StringVar(&configFragment, "config-fragment", "", `A JSON file containing a config fragment to be merged into the final config. This is useful for adding custom labels or other metadata to the image. When --config-media-type is set to a non-OCI type (e.g. application/vnd.cncf.helm.config.v1+json for Helm), this file is used as the entire config blob as-is.`)
	flagSet.StringVar(&configMediaType, "config-media-type", "", `Override the config blob media type. When set to application/vnd.oci.empty.v1+json, --config-fragment is optional; if omitted, an empty JSON config descriptor is produced with inlined data. For other non-OCI types (e.g. application/vnd.cncf.helm.config.v1+json for Helm charts), --config-fragment is required and used verbatim as the config blob with no OCI image structure.`)
	flagSet.StringVar(&configTemplates, "config-templates", "", `A JSON file containing template-expanded env, labels, and annotations values.`)
	flagSet.StringVar(&baseManifest, "base-manifest", "", `A JSON file containing a base manifest to be merged into the final manifest. This is useful for adding custom layers or other metadata to the image.`)
	flagSet.StringVar(&baseConfig, "base-config", "", `A JSON file containing a base config to be merged into the final config. This is useful for adding custom labels or other metadata to the image.`)
	flagSet.StringVar(&baseDescriptor, "base-descriptor", "", `A JSON file containing the descriptor of the base manifest.`)
	flagSet.StringVar(&manifestOutput, "manifest", "", `The output file for the final manifest.`)
	flagSet.StringVar(&configOutput, "config", "", `The output file for the final config.`)
	flagSet.StringVar(&descriptorOutput, "descriptor", "", `The output file for the descriptor of the manifest.`)
	flagSet.StringVar(&digestOutput, "digest", "", `The (optional) output file for the digest of the manifest. This is useful for postprocessing.`)
	flagSet.StringVar(&user, "user", "", `The username or UID which the process in the container should run as.`)
	flagSet.Var(&env, "env", `Environment variables to set in the container (can be specified multiple times as key=value).`)
	flagSet.StringVar(&envFile, "env-file", "", `A file containing environment variables, as JSON ({"KEY":"value"}, {"KEY":["v1","v2"]}, or ["KEY=value"]) or newline-delimited KEY=VALUE text (blank lines and lines starting with '#' are ignored). Values from --env take precedence over the file.`)
	flagSet.Var(&entrypoint, "entrypoint", `Command to execute when the container starts (can be specified multiple times).`)
	flagSet.Var(&cmd, "cmd", `Default arguments to the entrypoint (can be specified multiple times).`)
	flagSet.StringVar(&workingDir, "working-dir", "", `Working directory inside the container.`)
	flagSet.Var(&labels, "label", `Metadata labels for the container (can be specified multiple times as key=value).`)
	flagSet.StringVar(&additionalImageLabelsFile, "additional-image-labels-file", "", `A file of extra image-config labels, as JSON ({"KEY":"value"}, {"KEY":["v1","v2"]}, or ["KEY=value"]) or newline-delimited KEY=VALUE text (blank lines and lines starting with '#' are ignored). Merged into every config; values from --label take precedence over the file.`)
	flagSet.Var(&annotations, "annotation", `Metadata annotations for the manifest (can be specified multiple times as key=value).`)
	flagSet.StringVar(&stopSignal, "stop-signal", "", `Signal to stop the container.`)
	flagSet.StringVar(&created, "created", "", `A file containing a datetime string (RFC 3339 format) for when the image was created.`)
	flagSet.StringVar(&createdTimestamp, "created-timestamp", "", `A datetime string (RFC 3339 format) for when the image was created. Takes effect only if --created is unset; the "created" value from --config-templates takes precedence.`)
	flagSet.StringVar(&artifactType, "artifact-type", "", `Optional IANA media type of the artifact when the manifest is used for an artifact (e.g. application/vnd.cncf.helm.chart.v1, application/spdx+json).`)
	flagSet.StringVar(&subjectDescriptor, "subject-descriptor", "", `A JSON file containing the descriptor of the subject manifest or index.`)
	flagSet.StringVar(&sociIndexDescriptor, "soci-index-descriptor", "", `A JSON file containing the descriptor of this image's SOCI index. Its digest is recorded in the com.amazon.soci.index-digest manifest annotation (SOCI v2), which rewrites the manifest and changes its digest.`)
	flagSet.BoolVar(&omitPlatform, "omit-platform", false, `Leave the platform out of the manifest descriptor. Use this for manifests that describe an artifact rather than a container image (an ORAS artifact, a Helm chart, ...): they have no platform of their own, so --os/--architecture would fall back to whatever platform the build targeted.`)
	flagSet.BoolVar(&omitMediaType, "omit-media-type", false, `Leave the top-level mediaType field out of the manifest, to match a manifest written by a tool that omits it (such as helm push). The manifest descriptor keeps the image manifest media type.`)

	if err := flagSet.Parse(args); err != nil {
		flagSet.Usage()
		os.Exit(1)
	}
	if flagSet.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "Unexpected positional arguments: %s\n", strings.Join(flagSet.Args(), " "))
		flagSet.Usage()
		os.Exit(1)
	}

	if configMediaType != "" && configMediaType != specv1.MediaTypeImageConfig && configMediaType != api.MediaTypeEmptyJSON && configFragment == "" {
		fmt.Fprintf(os.Stderr, "--config-media-type %s requires --config-fragment\n", configMediaType)
		os.Exit(1)
	}

	// ARM64 defaults to v8 variant
	// See: https://github.com/containerd/platforms/blob/2e51fd9435bd985e1753954b24f4b0453f4e4767/platforms.go#L290
	if architecture == "arm64" && variant == "" {
		variant = "v8"
	}

	layers := make([]api.Descriptor, len(layerFromMetadataArgs))
	for i, layerFile := range layerFromMetadataArgs {
		layer, err := readLayerMetadata(layerFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to read layer metadata file %s: %v\n", layerFile, err)
			os.Exit(1)
		}
		layers[i] = layer
	}

	// Read config templates once if provided
	var templatesData *ConfigTemplates
	if configTemplates != "" {
		var err error
		templatesData, err = readConfigTemplates(configTemplates)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to read config templates: %v\n", err)
			os.Exit(1)
		}
	}

	// Read created timestamp if provided
	var createdTime *time.Time
	if created != "" {
		ct, err := readCreatedTimestamp(created)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to read created timestamp: %v\n", err)
			os.Exit(1)
		}
		createdTime = ct
	} else if inlineCreated := effectiveCreatedTimestamp(templatesData); inlineCreated != "" {
		ct, err := parseCreatedTimestamp(inlineCreated)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to parse created timestamp: %v\n", err)
			os.Exit(1)
		}
		createdTime = ct
	}

	descriptorVariant := variant
	var configRaw []byte
	if configMediaType == "" {
		configMediaType = specv1.MediaTypeImageConfig

		config, err := prepareConfig(layers, templatesData, createdTime)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to prepare config: %v\n", err)
			os.Exit(1)
		}

		descriptorVariant = config.Variant
		configRaw, err = json.Marshal(config)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to marshal config: %v\n", err)
			os.Exit(1)
		}
	} else if configMediaType == api.MediaTypeEmptyJSON && configFragment == "" {
		// Empty JSON config: "{}" encoded as base64 "e30="
		configRaw = []byte("{}")
	} else {
		// read the config fragment as-is instead of merging it with the base config
		// this is useful for non-OCI config media types (e.g. application/vnd.cncf.helm.config.v1+json for Helm charts)
		var err error
		configRaw, err = os.ReadFile(configFragment)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to read config fragment: %v\n", err)
			os.Exit(1)
		}
	}
	sha256Hash := sha256.Sum256(configRaw)

	layerDescriptors := make([]specv1.Descriptor, len(layers))
	for i, layer := range layers {
		// While the spec says Docker and OCI layer types SHOULD be fully interchangeable,
		// some tools like podman don't allow mixing and matching. For that reason, we
		// promote the old Docker type to the new OCI one.
		mediaType := layer.MediaType
		if mediaType == "application/vnd.docker.image.rootfs.diff.tar.gzip" {
			mediaType = api.TarGzipLayer
		}
		layerDescriptors[i] = specv1.Descriptor{
			MediaType:   mediaType,
			Digest:      digest.Digest(layer.Digest),
			Size:        layer.Size,
			Annotations: layer.Annotations,
		}
		if mediaType == api.MediaTypeEmptyJSON {
			layerDescriptors[i].Data = []byte("{}")
		}
	}

	configDescriptor := specv1.Descriptor{
		MediaType: configMediaType,
		Digest:    digest.NewDigestFromBytes(digest.SHA256, sha256Hash[:]),
		Size:      int64(len(configRaw)),
	}
	if configMediaType == api.MediaTypeEmptyJSON && configFragment == "" {
		configDescriptor.Data = configRaw
	}

	manifest := specv1.Manifest{
		Versioned: specs.Versioned{
			SchemaVersion: 2,
		},
		MediaType:    specv1.MediaTypeImageManifest,
		ArtifactType: artifactType,
		Config:       configDescriptor,
		Layers:       layerDescriptors,
	}
	if omitMediaType {
		manifest.MediaType = ""
	}

	// Set subject descriptor if provided
	if subjectDescriptor != "" {
		subjectData, err := os.ReadFile(subjectDescriptor)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to read subject descriptor file %s: %v\n", subjectDescriptor, err)
			os.Exit(1)
		}
		var subjectDesc specv1.Descriptor
		if err := json.Unmarshal(subjectData, &subjectDesc); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to decode subject descriptor: %v\n", err)
			os.Exit(1)
		}
		manifest.Subject = &subjectDesc
	}

	// Apply annotations from config templates or command line
	annotationsToApply := annotations
	if templatesData != nil && templatesData.Annotations != nil {
		annotationsToApply = templatesData.Annotations
	}

	// Set base image digest annotation if we have a base descriptor
	annotationsToApply, err := annotationsFromBaseImageDescriptorFile(baseDescriptor, annotationsToApply)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to compute annotations: %v\n", err)
		os.Exit(1)
	}

	// Set the SOCI index digest annotation (SOCI v2) if we have a SOCI index
	// descriptor. This links the image manifest to its SOCI index.
	annotationsToApply, err = annotationsFromSociIndexDescriptorFile(sociIndexDescriptor, annotationsToApply)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to compute SOCI annotations: %v\n", err)
		os.Exit(1)
	}

	if len(annotationsToApply) > 0 {
		manifest.Annotations = make(map[string]string)
		// Add annotations in sorted order to ensure determinism
		keys := make([]string, 0, len(annotationsToApply))
		for key := range annotationsToApply {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			manifest.Annotations[key] = annotationsToApply[key]
		}
	}

	manifestRaw, err := json.Marshal(manifest)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to marshal manifest: %v\n", err)
		os.Exit(1)
	}

	manifestSHA256 := sha256.Sum256(manifestRaw)
	descriptor := specv1.Descriptor{
		MediaType:    specv1.MediaTypeImageManifest,
		Digest:       digest.NewDigestFromBytes(digest.SHA256, manifestSHA256[:]),
		Size:         int64(len(manifestRaw)),
		ArtifactType: artifactType,
		Annotations:  manifest.Annotations,
	}

	// A manifest that describes an artifact rather than a container image -- an
	// ORAS artifact with an empty config, a Helm chart, ... -- has no platform of
	// its own, and --os/--architecture default to the platform the manifest happens
	// to be built for. Advertising that in an image index is both wrong (a runtime
	// may pick the artifact as the image for that platform) and non-reproducible,
	// because the default depends on the host that ran the build. Such manifests
	// ask for --omit-platform; everything else gets its platform.
	if !omitPlatform {
		platform := &specv1.Platform{
			Architecture: architecture,
			OS:           operatingSystem,
			Variant:      descriptorVariant,
		}
		// The EROFS layer spec wants the feature declared on the index's platform
		// descriptor as well as in the config, so an index can be filtered without
		// fetching every config. `img index` writes the descriptors this command
		// produces verbatim, so setting it here is enough.
		if hasErofsLayer(layers) {
			platform.OSFeatures = addOSFeature(platform.OSFeatures, api.ErofsOSFeature)
		}
		descriptor.Platform = platform
	}

	descriptorRaw, err := json.Marshal(descriptor)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to marshal manifest descriptor: %v\n", err)
		os.Exit(1)
	}

	if manifestOutput != "" {
		if err := os.WriteFile(manifestOutput, manifestRaw, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to write manifest to %s: %v\n", manifestOutput, err)
			os.Exit(1)
		}
	}
	if configOutput != "" {
		if err := os.WriteFile(configOutput, configRaw, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to write config to %s: %v\n", configOutput, err)
			os.Exit(1)
		}
	}
	if descriptorOutput != "" {
		if err := os.WriteFile(descriptorOutput, descriptorRaw, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to write manifest descriptor to %s: %v\n", descriptorOutput, err)
			os.Exit(1)
		}
	}
	if digestOutput != "" {
		digestFile, err := os.Create(digestOutput)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to create digest file %s: %v\n", digestOutput, err)
			os.Exit(1)
		}
		defer digestFile.Close()

		if _, err := fmt.Fprintf(digestFile, "%s", fmt.Sprintf("sha256:%x", manifestSHA256)); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to write digest to %s: %v\n", digestOutput, err)
			os.Exit(1)
		}
	}
}

func prepareConfig(layers []api.Descriptor, templatesData *ConfigTemplates, createdTime *time.Time) (specv1.Image, error) {
	// first, read the base config
	// then, layer the config fragment on top of it
	// finally, add our own stuff

	var config specv1.Image
	if baseConfig != "" {
		if err := overlayConfigFromFile(&config, baseConfig, true); err != nil {
			return config, fmt.Errorf("reading base config: %w", err)
		}
	}
	if configFragment != "" {
		if err := overlayConfigFromFile(&config, configFragment, false); err != nil {
			return config, fmt.Errorf("reading config fragment: %w", err)
		}
	}

	if err := overlayNewConfigValues(&config, layers, templatesData); err != nil {
		return config, fmt.Errorf("overlaying new config values: %w", err)
	}

	// Set created timestamp if provided
	if createdTime != nil {
		config.Created = createdTime
	}
	for _, layer := range layers {
		for _, historyEntry := range layer.History {
			config.History = append(config.History, specv1.History{
				Created:    historyEntry.Created,
				CreatedBy:  historyEntry.CreatedBy,
				Author:     historyEntry.Author,
				Comment:    historyEntry.Comment,
				EmptyLayer: historyEntry.EmptyLayer,
			})
		}
	}

	return config, nil
}

func readLayerMetadata(filePath string) (api.Descriptor, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return api.Descriptor{}, fmt.Errorf("opening layer metadata file: %w", err)
	}
	defer file.Close()

	var layer api.Descriptor
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&layer); err != nil {
		return api.Descriptor{}, fmt.Errorf("decoding layer metadata file: %w", err)
	}

	return layer, nil
}

func overlayConfigFromFile(config *specv1.Image, filePath string, isBase bool) error {
	file, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("opening config file: %w", err)
	}
	defer file.Close()

	var configFragment specv1.Image
	if err := json.NewDecoder(file).Decode(&configFragment); err != nil {
		return fmt.Errorf("decoding config file: %w", err)
	}

	// when merging, we need to perform some checks first
	if configFragment.OS != "" && config.OS != "" && configFragment.OS != config.OS {
		return fmt.Errorf("OS mismatch: %s != %s", configFragment.OS, config.OS)
	}
	if configFragment.Architecture != "" && config.Architecture != "" && configFragment.Architecture != config.Architecture {
		return fmt.Errorf("architecture mismatch: %s != %s", configFragment.Architecture, config.Architecture)
	}

	// merge the config fragment into the base config
	if configFragment.OS != "" {
		config.OS = configFragment.OS
	}
	if configFragment.Architecture != "" {
		config.Architecture = configFragment.Architecture
	}
	if isBase {
		config.Variant = configFragment.Variant
	}
	if configFragment.OSVersion != "" {
		config.OSVersion = configFragment.OSVersion
	}
	// History is reconstructed from per-layer metadata in prepareConfig; the base
	// config's redundant copy is intentionally not merged here, otherwise base
	// layers would be counted twice (history longer than rootfs.diff_ids).

	// merge config.Config
	if configFragment.Config.User != "" {
		config.Config.User = configFragment.Config.User
	}
	if configFragment.Config.ExposedPorts != nil {
		// replace the ExposedPorts map
		// so that we can unexpose ports
		// that were exposed in the underlying config
		config.Config.ExposedPorts = maps.Clone(configFragment.Config.ExposedPorts)
	}
	if configFragment.Config.Env != nil {
		// for environment variables, we need to replace items thar are in both
		// configs, but append new ones
		keysUnderlying := make(map[string]string, len(config.Config.Env))
		keysOverlay := make(map[string]string, len(configFragment.Config.Env))
		for _, env := range config.Config.Env {
			kv := strings.SplitN(env, "=", 2)
			if len(kv) != 2 {
				return fmt.Errorf("invalid environment variable format: %s (should be key=value)", env)
			}
			keysUnderlying[kv[0]] = kv[1]
		}
		for _, env := range configFragment.Config.Env {
			kv := strings.SplitN(env, "=", 2)
			if len(kv) != 2 {
				return fmt.Errorf("invalid environment variable format: %s (should be key=value)", env)
			}
			keysOverlay[kv[0]] = kv[1]
		}
		// replace the keys in the underlying config
		for i, env := range config.Config.Env {
			kv := strings.SplitN(env, "=", 2)
			if _, ok := keysOverlay[kv[0]]; ok {
				config.Config.Env[i] = fmt.Sprintf("%s=%s", kv[0], keysOverlay[kv[0]])
				delete(keysOverlay, kv[0])
			}
		}

		// append the new keys in the original order
		for _, env := range configFragment.Config.Env {
			kv := strings.SplitN(env, "=", 2)
			if _, ok := keysUnderlying[kv[0]]; !ok {
				config.Config.Env = append(config.Config.Env, env)
			}
		}
	}
	if configFragment.Config.Entrypoint != nil {
		config.Config.Entrypoint = slices.Clone(configFragment.Config.Entrypoint)
	}
	if configFragment.Config.Cmd != nil {
		config.Config.Cmd = slices.Clone(configFragment.Config.Cmd)
	}
	if configFragment.Config.Volumes != nil {
		config.Config.Volumes = maps.Clone(configFragment.Config.Volumes)
	}
	if configFragment.Config.WorkingDir != "" {
		config.Config.WorkingDir = configFragment.Config.WorkingDir
	}
	if configFragment.Config.Labels != nil {
		// merge labels
		if config.Config.Labels == nil {
			config.Config.Labels = maps.Clone(configFragment.Config.Labels)
		} else {
			maps.Copy(config.Config.Labels, configFragment.Config.Labels)
		}
	}
	if configFragment.Config.StopSignal != "" {
		config.Config.StopSignal = configFragment.Config.StopSignal
	}

	// inherit some fields if this is not a base config
	if !isBase {
		if !(config.Created == nil) && !configFragment.Created.IsZero() {
			config.Created = configFragment.Created
		}
		if configFragment.Author != "" {
			config.Author = configFragment.Author
		}
	}

	return nil
}

func overlayNewConfigValues(config *specv1.Image, layers []api.Descriptor, templatesData *ConfigTemplates) error {
	if config.OS != "" && operatingSystem != "" && config.OS != operatingSystem {
		return fmt.Errorf("OS mismatch: %s != %s", config.OS, operatingSystem)
	}
	if config.OS == "" {
		config.OS = operatingSystem
	}
	if config.Architecture != "" && architecture != "" && config.Architecture != architecture {
		return fmt.Errorf("architecture mismatch: %s != %s", config.Architecture, architecture)
	}
	if config.Architecture == "" {
		config.Architecture = architecture
	}
	if requireVariant {
		// Bazel already resolved the variant for tags, SOCI and downstream
		// selection. An opaque base config must not raise it here.
		if err := metadata.ValidateConfigPlatform(config.Platform, operatingSystem, architecture, variant); err != nil {
			return err
		}
		config.Variant = variant
	} else {
		config.Variant = metadata.MergedVariant(config.Platform, variant)
	}

	// Set the rootfs struct
	config.RootFS.Type = "layers"
	config.RootFS.DiffIDs = make([]digest.Digest, len(layers))
	for i, layer := range layers {
		config.RootFS.DiffIDs[i] = digest.Digest(layer.DiffID)
	}

	// An image whose layers are EROFS images has to declare it, so a runtime
	// that cannot mount them does not try. Derived from the layers rather than
	// asked of the user, because there is exactly one right answer.
	if hasErofsLayer(layers) {
		config.Platform.OSFeatures = addOSFeature(config.Platform.OSFeatures, api.ErofsOSFeature)
	}

	// Apply the image config value from the --user flag with three-way semantics:
	// the INHERIT_FROM_BASE sentinel inherits the base value, an empty string
	// unsets it, and any other value overrides it.
	applyStringConfig(&config.Config.User, user)

	// Apply environment variables from config templates or command line
	envToApply := env
	if templatesData != nil && templatesData.Env != nil {
		envToApply = templatesData.Env
	}

	// Merge in environment variables from an env file, if provided.
	// Entries from --env / templates take precedence over file entries.
	if envFile != "" {
		fileEnv, err := readEnvFile(envFile)
		if err != nil {
			return fmt.Errorf("failed to read env file %s: %w", envFile, err)
		}
		merged := make(map[string]string, len(fileEnv)+len(envToApply))
		maps.Copy(merged, fileEnv)
		maps.Copy(merged, envToApply)
		envToApply = merged
	}

	if len(envToApply) > 0 {
		// First, build a map of existing env vars
		existingEnv := make(map[string]bool)
		for i, envVar := range config.Config.Env {
			key := strings.SplitN(envVar, "=", 2)[0]
			if _, exists := envToApply[key]; exists {
				// Update existing env var
				config.Config.Env[i] = fmt.Sprintf("%s=%s", key, envToApply[key])
				existingEnv[key] = true
			}
		}
		// Add new env vars in sorted order to ensure determinism
		keys := make([]string, 0, len(envToApply))
		for key := range envToApply {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			if !existingEnv[key] {
				config.Config.Env = append(config.Config.Env, fmt.Sprintf("%s=%s", key, envToApply[key]))
			}
		}
	}

	// NOTE: Setting entrypoint clears Cmd, which is consistent with Docker/Dockerfile behavior.
	// This matches the behavior of rules_oci and crane.
	// See: https://github.com/bazel-contrib/rules_img/issues/368
	// See: https://github.com/bazel-contrib/rules_oci/issues/649
	// See: https://github.com/google/go-containerregistry/blob/c3d1dcc932076c15b65b8b9acfff1d47ded2ebf9/cmd/crane/cmd/mutate.go#L107
	//
	// Capture the inherited (base + fragment) entrypoint and cmd before either is
	// modified, so a sentinel item can be expanded to the original base value even
	// when setting the entrypoint has already cleared the inherited cmd.
	baseEntrypoint := slices.Clone(config.Config.Entrypoint)
	baseCmd := slices.Clone(config.Config.Cmd)

	// entrypoint and cmd use three-way semantics driven by the flag values:
	// a lone sentinel is a no-op (inherit), so inheriting the entrypoint does not
	// clear an inherited cmd; an empty list unsets the field; any other list is
	// set after expanding sentinel items against the captured base value. Setting
	// the entrypoint clears cmd (Docker semantics), matching the historical rule.
	switch {
	case isPureInherit(entrypoint):
		// inherit: leave the base entrypoint (and cmd) untouched
	case len(entrypoint) == 0:
		config.Config.Entrypoint = nil // unset; leave cmd to its own resolution
	default:
		config.Config.Entrypoint = expandInherit(entrypoint, baseEntrypoint)
		config.Config.Cmd = nil
	}

	switch {
	case isPureInherit(cmd):
		// inherit: leave cmd as-is (base value, or cleared by setting entrypoint)
	case len(cmd) == 0:
		config.Config.Cmd = nil // unset
	default:
		config.Config.Cmd = expandInherit(cmd, baseCmd)
	}

	applyStringConfig(&config.Config.WorkingDir, workingDir)

	// Apply labels from config templates or command line
	labelsToApply := labels
	if templatesData != nil && templatesData.Labels != nil {
		labelsToApply = templatesData.Labels
	}

	// Merge in build-wide labels from the --additional-image-labels-file, if
	// provided. Entries from --label / templates take precedence over the file,
	// mirroring how --env-file is merged above.
	if additionalImageLabelsFile != "" {
		fileLabels, err := readLabelsFile(additionalImageLabelsFile)
		if err != nil {
			return fmt.Errorf("failed to read additional image labels file %s: %w", additionalImageLabelsFile, err)
		}
		merged := make(map[string]string, len(fileLabels)+len(labelsToApply))
		maps.Copy(merged, fileLabels)
		maps.Copy(merged, labelsToApply)
		labelsToApply = merged
	}

	if len(labelsToApply) > 0 {
		if config.Config.Labels == nil {
			config.Config.Labels = make(map[string]string)
		}
		// Add labels in sorted order to ensure determinism
		keys := make([]string, 0, len(labelsToApply))
		for key := range labelsToApply {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			config.Config.Labels[key] = labelsToApply[key]
		}
	}

	applyStringConfig(&config.Config.StopSignal, stopSignal)

	return nil
}

// ConfigTemplates represents the structure of the config templates JSON file
type ConfigTemplates struct {
	Env         map[string]string `json:"env"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	Created     string            `json:"created"`
}

// applyStringConfig resolves a scalar config string field from its flag value
// with three-way semantics: the inheritFromBase sentinel leaves the inherited
// (base) value in place, an empty string unsets the field, and any other value
// overrides it.
func applyStringConfig(field *string, value string) {
	switch value {
	case inheritFromBase:
		// inherit: leave the base value in place
	case "":
		*field = "" // unset
	default:
		*field = value
	}
}

// isPureInherit reports whether a list is exactly the inheritFromBase sentinel,
// i.e. a plain "inherit from base" with no additional items. Such a list is a
// no-op so that inheriting the base entrypoint does not clear an inherited cmd.
func isPureInherit(list []string) bool {
	return len(list) == 1 && list[0] == inheritFromBase
}

// expandInherit returns list with every inheritFromBase sentinel item replaced,
// in place, by the items of base. A sentinel with no base expands to nothing.
func expandInherit(list, base []string) []string {
	out := make([]string, 0, len(list))
	for _, item := range list {
		if item == inheritFromBase {
			out = append(out, base...)
		} else {
			out = append(out, item)
		}
	}
	return out
}

// readConfigTemplates reads and parses the config templates JSON file
func readConfigTemplates(filePath string) (*ConfigTemplates, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("opening config templates file: %w", err)
	}
	defer file.Close()

	var templates ConfigTemplates
	if err := json.NewDecoder(file).Decode(&templates); err != nil {
		return nil, fmt.Errorf("decoding config templates file: %w", err)
	}

	return &templates, nil
}

// readEnvFile reads a file containing environment variables in JSON or
// newline-delimited KEY=VALUE form (see the kvfile package). Duplicate keys
// keep the last value.
func readEnvFile(filePath string) (map[string]string, error) {
	pairs, err := kvfile.ParseFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("reading env file: %w", err)
	}
	return kvfile.Flatten(pairs), nil
}

// readLabelsFile reads a file containing image-config labels in JSON or
// newline-delimited KEY=VALUE form (see the kvfile package). Duplicate keys
// keep the last value.
func readLabelsFile(filePath string) (map[string]string, error) {
	pairs, err := kvfile.ParseFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("reading labels file: %w", err)
	}
	return kvfile.Flatten(pairs), nil
}

// readCreatedTimestamp reads a file containing a timestamp string and parses it as RFC 3339
func readCreatedTimestamp(filePath string) (*time.Time, error) {
	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("reading created timestamp file: %w", err)
	}

	// Trim whitespace from the content
	timestampStr := strings.TrimSpace(string(content))
	if timestampStr == "" {
		return nil, fmt.Errorf("created timestamp file is empty")
	}

	return parseCreatedTimestamp(timestampStr)
}

// effectiveCreatedTimestamp returns the inline created timestamp to use: the
// template-expanded "created" value when it is non-empty (it expands to the
// empty string when stamping is inactive), else the literal --created-timestamp
// value. The image_manifest rule only ever sets one of the two.
func effectiveCreatedTimestamp(templatesData *ConfigTemplates) string {
	if templatesData != nil && templatesData.Created != "" {
		return templatesData.Created
	}
	return createdTimestamp
}

// parseCreatedTimestamp parses a datetime string as RFC 3339.
func parseCreatedTimestamp(timestampStr string) (*time.Time, error) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(timestampStr))
	if err != nil {
		return nil, fmt.Errorf("parsing timestamp as RFC 3339: %w", err)
	}

	return &t, nil
}

func annotationsFromBaseImageDescriptorFile(filePath string, annotations map[string]string) (map[string]string, error) {
	if len(filePath) == 0 {
		// We may not have a base image.
		return annotations, nil
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("reading descriptor file for base image: %w", err)
	}
	var desc specv1.Descriptor
	if err := json.Unmarshal(data, &desc); err != nil {
		return nil, fmt.Errorf("decoding descriptor file for base image: %w", err)
	}

	digest := desc.Digest.String()
	if len(digest) == 0 {
		return nil, errors.New("decoding descriptor file for base image: expected digest to be set")
	}

	if annotations == nil {
		annotations = make(map[string]string)
	}
	if _, exists := annotations["org.opencontainers.image.base.digest"]; !exists {
		annotations["org.opencontainers.image.base.digest"] = digest
	}

	return annotations, nil
}

// annotationsFromSociIndexDescriptorFile reads the descriptor of this image's
// SOCI index and records its digest in the com.amazon.soci.index-digest
// annotation (SOCI v2 linking). A pre-existing annotation is left untouched.
func annotationsFromSociIndexDescriptorFile(filePath string, annotations map[string]string) (map[string]string, error) {
	if len(filePath) == 0 {
		// SOCI is not enabled for this manifest.
		return annotations, nil
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("reading SOCI index descriptor file: %w", err)
	}
	var desc specv1.Descriptor
	if err := json.Unmarshal(data, &desc); err != nil {
		return nil, fmt.Errorf("decoding SOCI index descriptor file: %w", err)
	}

	digest := desc.Digest.String()
	if len(digest) == 0 {
		return nil, errors.New("decoding SOCI index descriptor file: expected digest to be set")
	}

	if annotations == nil {
		annotations = make(map[string]string)
	}
	if _, exists := annotations[api.SociIndexDigestAnnotation]; !exists {
		annotations[api.SociIndexDigestAnnotation] = digest
	}

	return annotations, nil
}
