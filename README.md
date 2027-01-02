<div align="center">

![rules_img logo](/.github/logo/light_hero.jpg#gh-light-mode-only)
![rules_img logo](/.github/logo/dark_hero.jpg#gh-dark-mode-only)

**Modern Bazel rules for building OCI container images with advanced performance optimizations**

Supports both **Bzlmod** and **WORKSPACE** setups. For WORKSPACE setup instructions, see the [releases page](https://github.com/bazel-contrib/rules_img/releases).

`rules_img` was originally written by (and receives ongoing support from) <br>
<a target="_blank" rel="noopener noreferrer" href="https://tweag.io/#gh-light-mode-only"><img src="./docs/visuals/tweag_light_mode.svg" alt="Tweag" style="width: 10rem;"></a><a target="_blank" rel="noopener noreferrer" href="https://tweag.io/#gh-dark-mode-only"><img src="./docs/visuals/tweag_dark_mode.svg" alt="Tweag" style="width: 10rem;"></a>.
</div>

## Features

- 🚀 **High Performance** - Minimizes data transfer and embraces *Build without the Bytes* from source code to container runtime
- 📦 **OCI Compliant** - Builds standard OCI images compatible with any container runtime
- 🔧 **Bazel Native** - No Docker daemon required, fully hermetic builds
- 🌍 **Multi-Platform** - Native cross-platform support through Bazel transitions
- ⚡ **eStargz / SOCI Support** - Lazy pulling optimization for faster container starts (eStargz or [SOCI](docs/soci.md))
- 🗜️ **Cache-efficient layers** - Skip storing layer tarballs in the Bazel remote cache. Layer rules emit a compact [stream representation](docs/compact-stream.md) instead, and the full layer tar is reconstructed on demand only at push/load time
- 🪶 **Smaller layers** - Deduplicates files using hardlinks
- ♻️ **Deduplicated transfers** - A blob several images share is downloaded from Bazel's remote cache once, and uploaded to a registry once (see [deduplicated push](docs/push-strategies.md#deduplicated-push), on registries that support blob mounting)
- 🎯 **Shallow Base Images** - Avoid downloading layers from huge base images like CUDA
- 🧱 **Bespoke Base Images** - Build your own base from scratch: directory skeleton, users, CA trust stores and shared libraries (see [base images](docs/base-images.md))
- 💽 **Filesystem layers** - Build [EROFS](docs/erofs-layers.md), [ext4, FAT32 or ISO 9660](docs/filesystems.md) images and [cpio](docs/filesystems.md#cpio) or [ZIP](docs/filesystems.md#zip) archives
- 🖴 **Disk images** - Assemble filesystem layers into a bootable GPT or MBR disk image, with a UEFI system partition, and optionally as an experimental extent stream (see [disk images](docs/disk-images.md))
- 🏢 **Enterprise Ready** - Remote Build Execution and Content Addressable Storage integration
- ☁️ **Push at Build Time** - Upload layers in parallel straight from the remote execution cluster to the registry; bytes never touch the machine running Bazel

## Installation

Add to your `MODULE.bazel`:

```starlark
bazel_dep(name = "rules_img", version = "0.3.29")
```

<details>
<summary>Configure default settings (optional) in <code>.bazelrc</code></summary>

```
# The compression algorithm to use ("gzip" or "zstd")
common --@rules_img//img/settings:compress=zstd

# For plain gzip, "auto" uses 1 worker in opt and 2 in fastbuild and dbg.
# 1 selects stdlib gzip; higher counts select pgzip. Set a fixed number
# to tune parallelism. Explicit "nproc" uses the available CPUs and can
# produce different gzip bytes on single- and multi-CPU hosts.
common --@rules_img//img/settings:compression_jobs=auto

# Compression level
# gzip: 0-9, where 0=no compression, 1=fast compression, 9=best compression
# zstd: 1-4, where 1=fast compression, 4=best compressions
# "auto" uses compilation mode defaults (-1 for default, 1 for fastbuild, 9 for opt)
# A level outside a codec's range (for example 6 for zstd) is ignored for that
# codec, which keeps its compilation mode default.
common --@rules_img//img/settings:compression_level=auto

# zstd window size as a power of two (10-29), like the zstd CLI's --long=n
# "auto" lets the compression level pick the window (at most 8 MiB).
# A larger window makes large layers smaller at compression level 4, at the
# cost of memory and parallelism. Plain zstd layers only.
common --@rules_img//img/settings:zstd_window_log=auto

# Support for seekable eStargz layers
# with the containerd stargz-snapshotter
common --@rules_img//img/settings:estargz=enabled

# Or a SOCI Index Manifest v2 for lazy pulling with the
# soci-snapshotter (see docs/soci.md)
common --@rules_img//img/settings:soci=enabled

# Create parent directory entries in tar files for all files
# When enabled, parent directories are automatically created in the tar for all file entries.
# This is disabled by default to avoid overwriting existing directory permissions in lower layers.
common --@rules_img//img/settings:create_parent_directories=disabled

# Terminate tar layers with the two zero-filled blocks POSIX requires at the end of
# a tar archive. Disabled by default because enabling it changes every layer digest.
# Enable it if a container runtime fails to unpack zstd or uncompressed layers
# because it cannot find the end of the archive.
common --@rules_img//img/settings:tar_end_of_archive=disabled

# How to handle duplicate tree artifacts (directories) in layers.
# "full" stores each tree at its intended path (no tree-level deduplication).
# "deduplicate_symlink" replaces duplicate trees with symlinks to the first occurrence.
common --@rules_img//img/settings:layer_tree_artifact_handling=full

# Whether directory outputs (the oci_layout output group and the internal sparse
# layouts) point at their blobs with relative symlinks that leave the tree
# artifact, instead of hardlinking/copying the blob in. Disable to get
# self-contained directories.
common --@rules_img//img/settings:treeartifact_symlinks=enabled

# How to handle runfiles when packaging binaries into layers.
# "auto" shares runfiles if RunfilesGroupInfo is provided, "shared" always shares,
# "private" never shares.
common --@rules_img//img/settings:runfiles_sharing_mode=auto

# Path for shared runfiles inside the image when runfiles sharing is enabled.
common --@rules_img//img/settings:runfiles_shared_path=/.shared_runfiles

# The platform an image_index with platforms is configured on, unless its
# index_platform attribute says otherwise.
# "inherited" uses the platform it is reached from, "multiarch" configures it
# once on a platform with no constraints.
common --@rules_img//img/settings:index_platform=inherited

# Opt-in to stamping of image_push rules
common --@rules_img//img/settings:stamp=disabled

# The push strategy to use (see below for more info).
# "eager", "lazy", "cas_registry", or "bes"
common --@rules_img//img/settings:push_strategy=eager

# Give every deploy operation that reads its blobs from Bazel's remote cache
# (every push strategy but "eager", and the lazy load strategy) a validation
# action that takes those blobs as action inputs, so the cache keeps them
# instead of evicting blobs no other action of the build refers to.
common --@rules_img//img/settings:validate_cas_blobs=disabled

# Default registry for image_push and image_push_spec when no explicit registry is set.
# Useful for setting a project-wide default so individual push rules don't need to repeat it.
common --@rules_img//img/settings:destination_registry=gcr.io

# Whether `img deploy` signs images after pushing them.
# "disabled" (default), "enabled" (signing failures fail the deploy), or
# "best_effort" (signing failures are warnings). Per-target `sign` attributes
# default to "auto", which defers to this flag. See docs/image-signing.md.
common --@rules_img//img/settings:sign=disabled

# The signing_config target selecting how images are signed (which signer plugin
# and its arguments). Used when a target enables signing without its own
# `sign_setting` attribute. See docs/image-signing.md.
common --@rules_img//img/settings:sign_setting=//path/to:release_signer

# The load strategy to use.
# "eager" or "lazy"
common --@rules_img//img/settings:load_strategy=eager

# The daemon to target with image_load
# "docker", "containerd", "podman", "containerization", "tar", or "generic"
# For "generic", set LOADER_BINARY environment variable at runtime
common --@rules_img//img/settings:load_daemon=docker

# Bazel remote cache to use for lazy pushing of container images.
# Uses the same format as Bazel's --remote_cache flag.
# Falls back to $IMG_REAPI_ENDPOINT env var.
common --@rules_img//img/settings:remote_cache=grpcs://remote.buildbuddy.io

# Remote instance name for REAPI requests.
# Same format as Bazel's --remote_instance_name flag.
# Set as instance_name in CAS RPCs and as path prefix in ByteStream resource names.
# Falls back to $IMG_REAPI_INSTANCE_NAME env var.
# Required by some RBE backends.
common --@rules_img//img/settings:remote_instance_name=my-instance-name

# Credential helper to use for registry requests and for authenticating gRPC
# connections during some push strategies.
# See docs/credential-helpers.md for exactly how rules_img uses it.
# Falls back to $IMG_CREDENTIAL_HELPER env var.
common --@rules_img//img/settings:credential_helper=tweag-credential-helper

# Optionally scope a credential helper to a single kind of operation. Each takes
# precedence over the generic credential_helper above and falls back to its own
# env var ($IMG_CREDENTIAL_HELPER_OCI_REGISTRY / $IMG_CREDENTIAL_HELPER_REMOTE_CACHE).
# common --@rules_img//img/settings:credential_helper_oci_registry=my-registry-helper
# common --@rules_img//img/settings:credential_helper_remote_cache=my-cache-helper

# Path to Docker configuration file for registry authentication.
# If set, this will be used as REGISTRY_AUTH_FILE for authenticating to registries
# when downloading image layers during build time (e.g., for lazy base image pulling).
# Typically set to ~/.docker/config.json or similar.
common --@rules_img//img/settings:docker_config_path=/home/user/.docker/config.json

# Push image content at build time as a Bazel validation action (mnemonic
# PushImage) for every image_manifest / image_index that has push_specs, and
# every image_push target. multi_deploy has no build-time push of its own (it
# deploys at `bazel run` time); the image_push / push_specs targets it references
# push at build time themselves, so nothing is pushed twice.
# "disabled" (default) does nothing; "best_effort" pushes but a failure only
# logs and the build still succeeds; "enabled" fails the build on a push failure.
common --@rules_img//img/settings:push_at_build_time=enabled

# Which output group drives the push-at-build-time actions. The outputs always go
# into a regular "push_at_build_time" output group, so a build can request the
# pushes with --output_groups=+push_at_build_time; with "validation" (default)
# they are additionally wired as a validation action, so they run on every build
# of the target. Output groups are not part of the build configuration, so
# "push_at_build_time" lets you turn the push on and off per invocation without
# discarding the analysis cache.
common --@rules_img//img/settings:push_at_build_time_output_group=push_at_build_time

# What the push-at-build-time actions push. "blobs" uploads every image blob (all
# layer blobs and the config blob), one action each; "blobs_and_manifests"
# additionally pushes the config and manifest(s) by digest, without writing any
# tag; "all" (default) also writes the tags, so the whole image exists in the
# registry under its tags after the build.
common --@rules_img//img/settings:push_at_build_time_content=all

# Optional staging repository for image blobs. When set, every blob (layers and
# config) is pushed to this repository (within the destination registry) and
# cross-mounted into the image's real repository when the manifest is pushed.
# Applies to both push-at-build-time and `bazel run` pushes.
common --@rules_img//img/settings:push_at_build_time_blob_repository=staging-blobs

# Optional staging repository for manifests, used only by push-at-build-time in
# the "blobs_and_manifests" and "all" modes. When set, the manifest(s)/index (and
# the config uploaded alongside them) are written to this repository instead of the
# image's real repository. It does not change where layer blobs are mounted from
# (that is push_at_build_time_blob_repository) and does not affect the `bazel run`
# deploy.
common --@rules_img//img/settings:push_at_build_time_manifest_repository=staging-manifests

# Forbid `img deploy` (image_push / multi_deploy) from uploading layer blob bytes.
# Layers may still be cross-mounted server-side or skipped when already present,
# but an actual upload fails loudly. Use when layer blobs are pushed at build time
# so a deploy that would re-upload them is caught instead of silently succeeding.
common --@rules_img//img/settings:forbid_layer_push=enabled

# Push in phases so a blob shared by several images is uploaded only once.
# `img deploy` asks the registry which manifests it already holds -- a manifest it
# serves proves its blobs are in that repository, so they are cross-mounted from
# there for free -- and uploads what is left to just one of the destination
# repositories (the first alphabetically), cross-mounting it into the others. Meant
# for registries that keep a separate blob store per repository name, where pushing
# K images that share their layers to K repository names otherwise uploads every
# shared layer K times. The upload-side counterpart to the local blob cache, which
# collapses the repeated *downloads* of such a layer. Needs no further
# configuration: the blobs go to a repository the deploy pushes to anyway.
#
# ONLY WORKS ON REGISTRIES THAT SHARE A BLOB BETWEEN REPOSITORIES: the whole point
# is to upload a blob once and have every other repository get it from there, so a
# push that opted in with "enabled" fails loudly on a registry that does neither of
# the two things which make that work, instead of silently uploading the blob into
# every repository. Use "best_effort" to upload the layer the ordinary way where it
# does not work, rather than failing. See docs/registry-support.md for what specific
# registries do, and docs/push-strategies.md#deduplicated-push.
common --@rules_img//img/settings:deduplicated_push=enabled

# Upload every blob the deduplicated push shares between repositories to one named
# repository and mount it from there, instead of letting the deploy pick a home
# repository per blob. One place to find, retain and clean up shared blobs -- and one
# repository a credential has to be able to read for the mounts to work.
common --@rules_img//img/settings:deduplicated_push_blob_repository=team/_blobs

# For registries that only expose a blob to other repositories once a manifest
# references it (JFrog Artifactory, for one): also upload a config blob and create a
# manifest referencing the shared blob in its home repository. The blob is then
# shared, so every other repository's own blob check finds it -- with or without a
# cross-mount.
common --@rules_img//img/settings:deduplicated_push_content=blobs_and_artificial_manifests

# Optional OCI distribution gateway endpoints. When set, registry requests made by
# build actions (lazy layer downloads and build-time uploads) are routed through
# the gateway (http://, https://, or unix:<socket>) instead of talking to the
# registry directly. registry_gateway is the shared fallback; the push/pull-specific
# flags take precedence. These set the IMG_REGISTRY_GATEWAY / IMG_REGISTRY_PUSH_GATEWAY
# / IMG_REGISTRY_PULL_GATEWAY environment variables for those actions.
common --@rules_img//img/settings:registry_gateway=unix:/run/img-gateway.sock
common --@rules_img//img/settings:registry_push_gateway=https://push-gateway.example.com
common --@rules_img//img/settings:registry_pull_gateway=https://pull-gateway.example.com

# Talk to registries insecurely: over plain HTTP instead of HTTPS, accepting
# untrusted TLS certificates. The equivalent of crane's --insecure, meant for local
# development registries (k3d, kind, `docker run registry:2`) that don't serve
# HTTPS. Applies to `bazel run` pushes/loads and to the registry-touching build
# actions. Hosts go-containerregistry already treats as local (localhost:PORT,
# *.localhost, 127.0.0.1, ::1, RFC1918 addresses) don't need it. Disables transport
# security for every registry the build talks to -- see
# docs/insecure-registries.md.
common --@rules_img//img/settings:insecure=enabled

# [Experimental] Store layers compactly instead of as full tarballs.
# When enabled, layer rules no longer produce the layer tar as a file output, so
# layer blobs are never written to (or fetched from) the Bazel remote cache.
# Each layer is instead represented by a compact stream, and the full layer tar is
# reconstructed on demand at push/load time, only when it is actually needed.
common --@rules_img//img/settings:experimental_compact_layers=enabled

# [Experimental] Inline small files directly into the compact stream instead of
# storing them as separate content-addressed references. Files smaller than this
# size (in bytes) are embedded inline; larger files become CAS references. Set to
# 0 to disable inlining. Only has an effect when compact layers are enabled.
common --@rules_img//img/settings:experimental_compact_layers_inline_threshold=4096

# [Experimental] When compact layers are enabled, also add a lazy action to
# every layer rule that reconstructs the real layer blob from its compact
# stream. This populates SingleLayerInfo.blob, so oci_layout, docker-save,
# image_index and image_optimize work with compact layers too. The action only
# runs if a requested target actually needs the blob -- see the "Materializing
# the blob on demand" section of docs/compact-stream.md for the added cost.
common --@rules_img//img/settings:experimental_compact_layers_materialize_blob=enabled

# Path prefix for entries in the layer `mtree` output group. "./" makes every
# entry an unambiguous full-path entry (recommended); "" emits bare tar paths and
# gives directory entries a trailing "/" so they still parse as full-path entries.
common --@rules_img//img/settings:mtree_path_prefix=./

# Comma-separated, ordered list of fields to include in the layer `mtree` output
# group, on a best-effort basis. Supported: type, size, mode, uid, uname, gid,
# gname, sha256, time, link, nlink, xattr.
common --@rules_img//img/settings:mtree_options=type,size,mode,uid,uname,gid,gname,sha256,time,link,nlink

# How the layer `mtree` output group is laid out. "tar" emits one entry per tar
# entry in exact tar order (whiteouts kept, no synthesized directories).
# "oci_layer_filesystem_applied_changeset" applies the layer as an OCI changeset
# to an empty filesystem (synthesizing missing parent directories and applying
# whiteouts) and serializes the resulting tree in a stable, sorted order.
common --@rules_img//img/settings:mtree_layer_layout=tar

# How the image `mtree` output group is laid out. An image `mtree` merges the
# per-layer `mtree` files (in layer order) into one spec.
# "oci_layer_filesystem_applied_changeset" (default) applies the layers as an OCI
# changeset to an empty filesystem, yielding the image's final filesystem view;
# "tar" concatenates the per-layer entries verbatim. The changeset layout needs
# the per-layer files to keep their whiteout markers, so leave mtree_layer_layout
# at "tar" when using it.
common --@rules_img//img/settings:mtree_image_layout=oci_layer_filesystem_applied_changeset

# How org.opencontainers.image.ref.name is set in the docker save index.json.
# "full_reference" (default) writes the full image reference
# (e.g. registry.io/repo:tag). This is what most tools expect: rules_oci,
# skopeo, and containerd all use the full reference to identify images.
# "tag_only" writes just the tag (e.g. "tag"), which is what the OCI image
# spec technically recommends. Use this if you need strict spec compliance, but
# note that tools relying on the full reference to look up images will not find
# them.
common --@rules_img//img/settings:oci_ref_name=full_reference

# A file of extra image-config labels merged into every image's config.json.
# The value is a single-file label (not an inline value): point it at a target
# whose one file lists labels as newline-delimited KEY=VALUE, a JSON object
# ({"key":"value"}), or a JSON array (["key=value"]). These labels are applied
# to every image and are NOT template-expanded; per-target `labels`/`label_files`
# take precedence over the file. Defaults to an empty file (no extra labels).
common --@rules_img//img/settings:additional_image_labels_file=//path/to:image_labels
```

</details>
<br/>

## Quick Start

### 1. Pull a Base Image

Add a base image to `MODULE.bazel`:

```starlark
pull = use_repo_rule("@rules_img//img:pull.bzl", "pull")

pull(
    name = "ubuntu",
    digest = "sha256:1e622c5f073b4f6bfad6632f2616c7f59ef256e96fe78bf6a595d1dc4376ac02",
    registry = "index.docker.io",
    repository = "library/ubuntu",
    tag = "24.04",
)
```

### 2. Package Your App

If you have any `*_binary` target in Bazel (`cc_binary`, `go_binary`, `py_binary`, `java_binary`, `rust_binary`, ...), you can package it into a container image with `image_from_binary`:

```starlark
load("@rules_img//img:image.bzl", "image_from_binary")

cc_binary(
    name = "server",
    srcs = ["main.cc"],
    deps = [":server_lib"],
)

image_from_binary(
    name = "image",
    binary = ":server",
    base = "@ubuntu",
)
```

That's it. The image's entrypoint, cmd, env, and working directory are automatically configured from the binary target:

- **entrypoint** is set to the binary's path inside the image
- **cmd** is populated from the binary's `args` attribute
- **env** is populated from the binary's `env` attribute (or `RunEnvironmentInfo` provider)
- **working_dir** is set to the binary's runfiles root (when `include_runfiles = True`)

For multi-platform images, set the `platforms` attribute:

```starlark
image_from_binary(
    name = "image",
    binary = ":server",
    base = "@ubuntu",
    platforms = [
        "//:linux_amd64",
        "//:linux_arm64",
    ],
)
```

### 3. Push to a Registry

```starlark
load("@rules_img//img:push.bzl", "image_push")

image_push(
    name = "push",
    image = ":image",
    registry = "ghcr.io",
    repository = "my-project/app",
    tag = "latest",
)
```

Run with:
```bash
bazel run //:push
```

### 4. Load into a Local Daemon

```starlark
load("@rules_img//img:load.bzl", "image_load")

image_load(
    name = "load",
    image = ":image",
    registry = "ghcr.io",
    repository = "my-project/app",
    tag = "latest",
)
```

Run with:
```bash
bazel run //:load
```

`image_load` accepts the same `registry` / `repository` / `tag` split as
`image_push`, or a single reference such as `tag = "my-app:latest"` for
`rules_oci` compatibility. The loader prints the short name and keeps it in
`RepoTags`. For Docker's containerd image store, it uses the storage key
`docker.io/library/my-app:latest` so `docker image inspect my-app:latest`
can find the image. See [Image names](/docs/load.md#image-names).

### Composing Images from Layers

For more control over the image contents, you can compose images from individual layers using `image_layer` and `image_manifest`:

```starlark
load("@rules_img//img:layer.bzl", "image_layer")
load("@rules_img//img:image.bzl", "image_manifest")

# Create a layer from files...
image_layer(
    name = "app_layer",
    srcs = {
        "/app/bin/server": "//cmd/server",
        "/app/config": "//configs:prod",
    },
    compress = "zstd",  # Use zstd compression (optional, uses global default otherwise)
)

# ... and a second layer (add as many as you need)
image_layer(
    name = "data_layer",
    srcs = {"/data/logo.png": "@static_assets//:logo.png"},
)

# Build a container image:
# This will contain all layers from base (if set) and the layers given in "layers" (in the specified order).
# Try to put frequently changing layers last for better performance.
image_manifest(
    name = "app_image",
    base = "@ubuntu", # Optional: build "from scratch" without base.
    layers = [
        ":data_layer",
        ":app_layer",
    ],
    config_fragment = "config.json",  # Optional image configuration, uses sane defaults.
)
```

### Multi-Platform Images

If you're using `image_from_binary`, just pass the `platforms` attribute (see [step 2](#2-package-your-app)).

When composing images from layers with `image_manifest`, use `image_index` with the builtin transitions feature:

```starlark
load("@rules_img//img:image.bzl", "image_manifest", "image_index")

# Create platform-specific images
image_manifest(
    name = "app",
    layers = [":app_layer"],
)

# Combine into multi-platform index
image_index(
    name = "multiarch_app",
    manifests = [":app"],
    platforms = [
        "//:linux_amd64",
        "//:linux_arm64",
    ],
)
```

For more details on working with platforms, architecture variants, and building images for macOS Docker daemons, see the [Platforms Guide](docs/platforms.md).

### Registry Authentication

`rules_img` uses a multi-keychain approach to authenticate with container registries. When pushing or pulling images, each keychain is tried in order until one provides credentials for the target registry:

| Priority | Keychain | Registries | Credential Source |
|----------|----------|------------|-------------------|
| 1 | **Bazel credential helper** | Any | `--@rules_img//img/settings:credential_helper_oci_registry` or `credential_helper`; `IMG_CREDENTIAL_HELPER_OCI_REGISTRY` or `IMG_CREDENTIAL_HELPER` env var |
| 2 | **Host-scoped environment credentials** | One normalized registry host | `IMG_REGISTRY_AUTH_HOST` with username/password or a bearer token. For injected secrets only — see [Authenticating Build Actions](docs/authenticating-build-actions.md#buildbuddy-inject-short-lived-credentials). |
| 3 | **Inline Docker config** | Any | `IMG_DOCKER_CONFIG_INLINE` env var (the JSON contents of a `config.json`). For injected secrets only — see [Authenticating Build Actions](docs/authenticating-build-actions.md#4-inline-docker-config-from-an-injected-environment-variable). |
| 4 | **Docker / Podman config** | Any | `~/.docker/config.json`, `$DOCKER_CONFIG/config.json`, `${XDG_RUNTIME_DIR}/containers/auth.json` |
| 5 | **Google** | `gcr.io`, `*.pkg.dev` | [Application Default Credentials](https://cloud.google.com/docs/authentication/application-default-credentials) (workload identity, `gcloud auth login`, service account keys) |
| 6 | **Amazon ECR** | `*.dkr.ecr.*.amazonaws.com` | Ambient AWS credentials (env vars, `~/.aws/`, EC2/ECS instance roles). See [ECR credential helper docs](https://github.com/awslabs/amazon-ecr-credential-helper#usage). |

The first keychain that returns credentials wins — subsequent keychains are not consulted.

#### Setting up Credentials

**Docker / Podman** (works for any registry):

```bash
# Docker Hub
docker login

# Private registries
docker login ghcr.io
docker login registry.example.com

# Podman (stores in ${XDG_RUNTIME_DIR}/containers/auth.json)
podman login registry.example.com
```

**Google Cloud** (gcr.io, Artifact Registry):

```bash
# Local development
gcloud auth application-default login

# CI / GKE — workload identity is used automatically, no setup required.
```

**Amazon ECR**:

```bash
# Local development — authenticate via AWS CLI
aws configure
# or
aws sso login

# CI / ECS / EC2 — instance roles and IRSA are used automatically, no setup required.
```

**Bazel credential helper** (any registry, highest priority):

```bash
# In .bazelrc
common --@rules_img//img/settings:credential_helper=my-credential-helper

# Or scope it to registry operations only, so it does not affect the remote cache:
common --@rules_img//img/settings:credential_helper_oci_registry=my-credential-helper
```

This uses the same credential helper protocol as Bazel itself. See the [Bazel credential helper spec](https://github.com/bazelbuild/proposals/blob/main/designs/2022-06-07-bazel-credential-helpers.md) for details, and [docs/credential-helpers.md](docs/credential-helpers.md) for how to scope a helper to the registry or the remote cache with the `credential_helper_oci_registry` / `credential_helper_remote_cache` settings.

#### Bazel Sandbox and Authentication

When Bazel runs actions in a sandbox, it may hide certain environment information like the current username and home directory. This can prevent `rules_img` from finding your Docker credential files.

If you encounter authentication failures, explicitly configure the path to your Docker configuration file:

```bash
# In your .bazelrc or on the command line
common --@rules_img//img/settings:docker_config_path=/home/username/.docker/config.json
```

Replace `/home/username/` with your actual home directory path. This setting affects build-time blob downloads, push, load, and multi-deploy operations.

Additionally, the `DOCKER_CONFIG` environment variable is inherited from your shell environment for push, load, and multi-deploy operations:

```bash
export DOCKER_CONFIG=/path/to/docker/config/dir
bazel run //:push_image
```

#### Debugging

Set `IMG_AUTH_DEBUG=1` to see which keychains are tried and which one provides credentials:

```
IMG_AUTH_DEBUG: keychain "registry environment" for ghcr.io: no credentials, trying next
IMG_AUTH_DEBUG: keychain "docker config" for ghcr.io: no credentials, trying next
IMG_AUTH_DEBUG: keychain "google" for ghcr.io: no credentials, trying next
IMG_AUTH_DEBUG: keychain "amazon ecr" for ghcr.io: no credentials, trying next
```

It also logs every time a credential helper actually runs (answers it caches are reused without running it again), along with the helper's own output: the stderr of an `IMG_CREDENTIAL_HELPER`, and the debug log of the built-in Amazon ECR helper.

#### Troubleshooting

If you're experiencing authentication issues:

1. **Enable debug logging**: Set `IMG_AUTH_DEBUG=1` to see which keychains are being consulted
2. **Verify credentials exist**: Check that `~/.docker/config.json` or `${XDG_RUNTIME_DIR}/containers/auth.json` contains the registry
3. **Check permissions**: Ensure the credential file is readable by the user running Bazel
4. **Test with Docker/Podman**: If `docker pull` or `podman pull` works, `rules_img` should work too
5. **Bazel sandbox issues**: If authentication works outside Bazel but fails during builds, try setting `--@rules_img//img/settings:docker_config_path` to your Docker config file path

### Language-specific examples

Any language that produces a `*_binary` target can be packaged with `image_from_binary`. These examples show both the simple `image_from_binary` approach and more advanced layer composition:

* [C++](/e2e/cc/)
* [Go](/e2e/go/)
* [JS / TS](/e2e/js/)
* [Python](/e2e/python/)
* [Custom Distroless base image](/e2e/generic/custom_distroless_base_image/)

## Comparison with rules_oci

Both `rules_img` and `rules_oci` are modern Bazel rulesets for building OCI container images. While they share the goal of hermetic, reproducible container builds, they take fundamentally different architectural approaches.
`rules_oci` uses the [oci image layout][oci-image-layout] as an on-disk representation of container images at every step (base image pull, `oci_image` rule, `oci_image_index` rule).
Additionally, `rules_oci` chooses to use only off-the-shelf, pre-built tools for assembling images.
`rules_img` chooses to use providers that contain just enough information as needed for subsequent steps. We also use customized tools, instead of prebuilt ones.
This results in a more complex implementation, but also allows for interesting optimizations.

- ✅ [Shallow base image pulling](#shallow-base-image-pulling)
- ✅ [Layers are produced in a single action](#single-action-layers)
- ✅ [Deduplication of layer contents](#layer-optimization)
- ✅ [Advanced push strategies](#advanced-push-strategies)
- ✅ [eStargz / SOCI support for lazy pulling](#estargz-lazy-pulling)
- ✅ [Incremental loading into daemons](#incremental-loading)

## Published Images

The following service images are published to GitHub Container Registry on every
commit to main (as `<version>-<date>-<sha>`) and on every version tag (as
`<version>` and `latest`). All images are multi-platform (linux/amd64,
linux/arm64).

| Image | Description |
|---|---|
| `ghcr.io/bazel-contrib/rules_img/oci-distribution-gateway` | Registry gateway: build actions speak the OCI distribution protocol to it anonymously; it authenticates upstream and enforces a policy file. See [docs](img_tool/cmd/oci-distribution-gateway/README.md). |
| `ghcr.io/bazel-contrib/rules_img/cas-registry` | CAS-backed container registry for the [CAS push strategy](docs/push-strategies.md#cas-registry-push): reads layer blobs directly from a REAPI CAS instead of storing them itself. |
| `ghcr.io/bazel-contrib/rules_img/bes-listener` | Build Event Stream listener for the [BES push strategy](docs/push-strategies.md#bes-push): assembles and pushes images as a side-effect of Bazel's BES uploads. |
| `ghcr.io/bazel-contrib/rules_img/img` | The `img` command-line tool, as a container image and as an [ORAS](https://oras.land) artifact (one layer per platform, titled after the matching GitHub release asset). |

## Documentation

- [API Reference](docs/)
  - **Layer Rules**
    - [`image_layer`](docs/layer.md#image_layer) - Create layers from files
    - [`layer_from_binary`](docs/layer.md#layer_from_binary) - Create a layer from a `*_binary` target
    - [`layer_from_tar`](docs/layer.md#layer_from_tar) - Create layers from tar archives
    - [`layer_from_zip`](docs/layer.md#layer_from_zip) - Create layers from ZIP archives
    - [`file_metadata`](docs/layer.md#file_metadata) - Helper for specifying file attributes of `image_layer` rule.
    - [`file_capabilities`](docs/linux_capabilities.md#file_capabilities) - Helper that gives a file Linux capabilities, like `setcap`, with `CAP_*` constants to combine
  - **Layer Format Options**
    - [`erofs_config`](docs/layer.md#erofs_config) - Options for layers written as an EROFS filesystem image
    - [`ext4_config`](docs/layer.md#ext4_config) - Options for layers written as an ext4 filesystem image
    - [`fat32_config`](docs/layer.md#fat32_config) - Options for layers written as a FAT32 filesystem image
    - [`iso9660_config`](docs/layer.md#iso9660_config) - Options for layers written as an ISO 9660 filesystem image
    - [`iso9660_boot_entry`](docs/layer.md#iso9660_boot_entry) - One El Torito boot entry of an ISO 9660 image
    - [`cpio_config`](docs/layer.md#cpio_config) - Options for layers written as a cpio archive
    - [`zip_config`](docs/layer.md#zip_config) - Select Deflate or Store for ZIP archives
  - **Image Rules**
    - [`image_from_binary`](docs/image.md#image_from_binary) - Package a `*_binary` target into a container image
    - [`image_manifest`](docs/image.md#image_manifest) - Build single-platform images
    - [`image_index`](docs/image.md#image_index) - Build multi-platform image indexes
    - [`image_manifest_from_oci_layout`](docs/convert.md#image_manifest_from_oci_layout) - Convert oci_image to image_manifest
    - [`image_index_from_oci_layout`](docs/convert.md#image_index_from_oci_layout) - Convert oci_image_index to image_index
    - [`image_manifest_from_archive`](docs/convert.md#image_manifest_from_archive) - Convert a Docker save or OCI layout tar archive to a single-platform image manifest
    - [`image_index_from_archive`](docs/convert.md#image_index_from_archive) - Convert a multi-platform OCI layout or Docker save tar archive to an image index
    - [`image_flatten`](docs/convert.md#image_flatten) - Squash all layers of an image or index into a single layer per platform
    - [`image_optimize`](docs/image.md#image_optimize) - Rewrite every available layer in an image manifest or image index
  - **Base Image Rules**
    - [`base_image_layer`](docs/base_images.md#base_image_layer) - Build a single flat layer from base image content descriptions
    - [`linux_skeleton`](docs/base_images.md#linux_skeleton) - The empty directory skeleton of a Linux base image
    - [`etc_passwd`](docs/base_images.md#etc_passwd) - `/etc/passwd`, `/etc/group`, `/etc/shadow` and home directories, from [`passwd_entry`](docs/base_images.md#passwd_entry) and [`group_entry`](docs/base_images.md#group_entry)
    - [`etc_environment`](docs/base_images.md#etc_environment) - `/etc/environment`, the system-wide environment file read by PAM
    - [`etc_hosts`](docs/base_images.md#etc_hosts) - `/etc/hosts`, the static hostname table
    - [`etc_release`](docs/base_images.md#etc_release) - `/etc/os-release` (and optionally `/etc/lsb-release`)
    - [`system_libraries`](docs/base_images.md#system_libraries) - The shared libraries of a Linux base image
    - [`trust_store`](docs/base_images.md#trust_store) - A CA certificate trust store
  - **Push, Pull and Load Rules**
    - [`pull`](docs/pull.md#pull) - Repository rule for pulling base images
    - [`images`](docs/extensions.md#images) - Module extension for pulling base images (EXPERIMENTAL)
      - [`images.pull`](docs/extensions.md#images.pull) - Pull a base image
      - [`images.referrers`](docs/extensions.md#images.referrers) - Attach referrers (signatures, SBOMs) to a manifest pulled by any module
      - [`images.settings`](docs/extensions.md#images.settings) - Registry authentication, downloader and hub repository settings
    - [`image_push`](docs/push.md#image_push) - Push images to registries
    - [`image_push_spec`](docs/push.md#image_push_spec) - Push configuration without a specific image, for use with `push_specs`
    - [`image_load`](docs/load.md#image_load) - Load images into container daemons
    - [`image_load_spec`](docs/load.md#image_load_spec) - Load configuration without a specific image, for use with `load_specs`
    - [`multi_deploy`](docs/multi_deploy.md#multi_deploy) - Deploy multiple operations as unified command
    - [`signing_config`](docs/signing.md#signing_config) - Configure how `img deploy` signs pushed images
  - **Test Rules**
    - [`image_structure_test`](docs/test.md#image_structure_test) - Validate image structure (config + mtree) using container-structure-test configs
    - [`image_size_test`](docs/test.md#image_size_test) - Budget wasted and duplicated bytes across an image's layers (per-layer mtrees)
  - **Disk Image Rules**
    - [`disk_image`](docs/disk_image.md#disk_image) - Assemble partitions into a GPT or MBR disk image
    - [`disk_partition`](docs/disk_image.md#disk_partition) - Describe one partition of a `disk_image`
    - [`image_dd`](docs/dd.md#image_dd) - Write the bytes of a disk image or a layer to a file or a block device
  - **Special artifacts**
    - [`layer_from_file`](docs/layer.md#layer_from_file) - Create layers from custom blobs (not tar files)
    - [`oras_file_layer`](docs/oras.md#oras_file_layer) - Create oras artifact layers from individual files
    - [`oras_layer`](docs/oras.md#oras_layer) - Create oras tree layers from files and directories
- `img` tool [![Go Reference](https://pkg.go.dev/badge/github.com/bazel-contrib/rules_img/img_tool.svg)](https://pkg.go.dev/github.com/bazel-contrib/rules_img/img_tool)
- [Maintaining Pulled Images](docs/maintaining-pulled-images.md) - `bazel run @rules_img//img/pull:update` (and `:pin`, `:referrers`, `:list`) to update pulled base images to newer versions, and pin their tags and referrers (signatures, SBOMs), with buildozer
- [Platforms Guide](docs/platforms.md) - Working with Bazel platforms, architecture variants, and multi-platform builds
- [Supply Chain Security](docs/supply-chain.md) - SBOMs for every image (from base image SBOMs, `package_metadata` and layer scans), pushed, signed and attested along with the image
- [Image Signing Guide](docs/image-signing.md) - Sign pushed images with pluggable signer plugins (Notation, cosign, or your own)
- [Push Strategies](docs/push-strategies.md) - Push strategies and [push at build time](docs/push-strategies.md#push-at-build-time)
- [Remote Cache Reliability](docs/remote-cache.md) - How the `img` tool talks to Bazel's remote cache: retries, timeouts, message sizes, connection pooling and resumable transfers
- [Registry Support Matrix](docs/registry-support.md) - Which registries mount blobs across repositories, serve OCI 1.1 referrers, or share blobs on their own — and which features need what
- [Authenticating Build Actions](docs/authenticating-build-actions.md) - Registry credentials for build-time pull/push, and the OCI distribution gateway
- [Insecure (Plain-HTTP) Registries](docs/insecure-registries.md) - Push to a local development registry that speaks HTTP or has an untrusted certificate
- [EROFS Layers](docs/erofs-layers.md) - Support for creating layers as EROFS filesystems, instead of tar changesets
- [Other Filesystem Formats](docs/filesystems.md) - Other filesystem formats supported by rules_img, including ext4, FAT32, ISO 9660, cpio, ZIP and EROFS
- [Compact Stream Representation](docs/compact-stream.md) - On-disk format behind the experimental cache-efficient layers (`experimental_compact_layers`)
- [Disk Images](docs/disk-images.md) - Assemble filesystem layers into a bootable GPT or MBR disk image
- [Extent Streams](docs/extent-stream.md) - Experimental format that describes a disk image as references to the streams of its partitions
- [Pre-release Versions](docs/pre-releases.md) - Depend on a commit of rules_img before it is released, from the pre-release registry
- [Migration Guide from rules_oci](docs/migration-from-rules_oci.md)

## Key Differences Explained

### Shallow Base Image Pulling

Unlike rules_oci which downloads all layers of a base image, rules_img uses a "shallow pull" approach. When you reference a base image like CUDA (which can be 10+ GB), rules_img only downloads the manifest and config - not the actual layer blobs. The layers are only downloaded when and if they're needed during push operations.

This results in:
- **Faster builds** - No waiting for large base image downloads
- **Reduced bandwidth** - Only download what you actually use
- **True Build-without-the-bytes** - Other rulesets download base layers to your local machine in a repository rule. This step cannot be remotely executed and is repeated on every machine running Bazel.

Example with a large CUDA base image:
```starlark
# This won't download the 10GB of CUDA layers!
pull(
    name = "cuda",
    digest = "sha256:...",
    registry = "index.docker.io",
    repository = "nvidia/cuda",
)
```

### Single Action Layers

rules_img produces both the layer blob and its metadata in a single Bazel action. This design has several advantages:

- **Remote execution friendly** - Single action works better with RBE
- **Image Manifest only depends on metadata** - In rules_oci, image actions depend on the actual blobs of their base image and layers, which must be available during the manifest writing action.

The metadata includes the layer's digest, size, and diff ID, all computed during layer creation.

### Layer Optimization

When writing a tar layer, rules_img uses hardlinks to deduplicate identical files.
This allows for smaller container images.

### Advanced Push Strategies

rules_img offers four sophisticated push strategies compared to rules_oci's traditional approach. These strategies enable:
- **Faster CI/CD** - Avoid unnecesary file transfer
- **Build without the bytes** - Never materialize container layers on your local machine
- **Scalability** - Designed for organizations with thousands of builds per day

| Strategy | Description | Use Case | Requirements |
|----------|-------------|----------|--------------|
| [`eager`](docs/push-strategies.md#eager-push) | Traditional push, download all blobs to the machine running Bazel, then uploads all blobs. | Simple deployments | Normal container registry |
| [`lazy`](docs/push-strategies.md#lazy-push) | Checks registry first, skips existing blobs and streams missing blobs from Bazel's remote cache | Faster CI/CD and Build without the Bytes | Bazel remote cache |
| [`cas_registry`](docs/push-strategies.md#cas-registry-push) | Uses special container registry that is directly connected to Bazel's remote cache | Fast development cycles. | Special container registry (`cmd/registry`), Bazel remote cache |
| [`bes`](docs/push-strategies.md#bes-push) | Image push happens as side-effect of BES upload. Requires self-hosted BES server. | Extremely fast and efficient for large organizations. | Special BES backend (`cmd/bes`), Bazel remote cache |

See the [Push Strategies Guide](docs/push-strategies.md) for detailed information about each strategy.

You can also [**push at build time**](docs/push-strategies.md#push-at-build-time): layers upload in parallel directly from the remote execution cluster to the registry, so the bytes never touch the machine running Bazel. Build actions then need registry access — see [Authenticating Build Actions](docs/authenticating-build-actions.md).

### eStargz Lazy Pulling

rules_img has first-class support for eStargz (enhanced stargz), enabling "lazy pulling" at container runtime. This means:

- **Instant container starts** - Containers can start before all layers download
- **Bandwidth savings** - Only accessed files are downloaded
- **Seekable layers** - Random access to files within compressed layers

Combined with containerd's stargz-snapshotter, this can reduce container startup time from minutes to seconds for large images.

```starlark
image_layer(
    name = "optimized_layer",
    srcs = {...},
    estargz = "enabled",  # Enable seekable compression
)
```

The same setting can be globally enabled using `--@rules_img//img/settings:estargz=enabled`.
Read the [stargz-snapshotter documentation][stargz-snapshotter] for more information.

As an alternative, rules_img can emit a [SOCI Index Manifest v2](docs/soci.md) for lazy
pulling with the [soci-snapshotter][soci-snapshotter] — enable
`--@rules_img//img/settings:soci=enabled` (or the per-layer / per-manifest `soci`
attribute) and wrap the image in an `image_index`. See the [SOCI guide](docs/soci.md).

### Incremental Loading

rules_img loads images incrementally and efficiently by directly interfacing with the containerd API. This provides significant performance advantages over traditional approaches:

- **Direct containerd integration** - When Docker is configured with containerd storage, rules_img bypasses `docker load` entirely
- **Direct [Apple container](https://github.com/apple/container) integration** - With `daemon = "containerization"`, rules_img talks to the container daemon ([Containerization framework](https://github.com/apple/containerization)) directly instead of using `container image load`
- **Incremental blob loading** - Only new or changed layers are loaded, existing blobs are skipped
- **Streaming architecture** - No temporary tar files or buffering entire images in memory
- **Platform selection** - Load only the platforms you need from multi-platform images

The performance difference is dramatic, especially for large images:

```bash
# Load only the platform you need
bazel run //my:image_load -- --platform linux/amd64

# Incremental loading: only new layers are transferred
# Second load of a slightly modified image is near-instant
bazel run //my:image_load  # Only changed layers loaded!
```

When Docker doesn't support containerd storage, rules_img automatically falls back to `docker load` with a clear warning about the performance impact.

This is particularly powerful in development workflows where you're iterating on application layers while keeping large base images (like CUDA) unchanged - subsequent loads only transfer your small application layers.

**Future Docker Support**: Docker is planning to expose its contentstore API in version 29.0.0, which will enable native incremental loading ([moby/moby#44369](https://github.com/moby/moby/issues/44369)). Once this ships, rules_img will adopt it to provide incremental loading performance even when the containerd socket isn't directly accesible by users. This will bring the same efficiency benefits to all Docker users, regardless of their platform or configuration.

## Users

- [Aalyria Spacetime](https://github.com/aalyria/api)
- [Arm](https://www.arm.com)
- [Aurora](https://aurora.tech)
- [BMW](https://www.bmw.com)
- [Bonanza](https://github.com/bonanzabuild/bonanza)
- [Booking.com](https://github.com/bookingcom/rules_containers_util)
- [Boston Dynamics](https://bostondynamics.com)
- [Buildbarn](https://github.com/buildbarn/bb-storage)
- [BuildBuddy](https://github.com/buildbuddy-io/buildbuddy)
- [Cognite](https://www.cognite.com)
- [Datadog](https://github.com/DataDog/datadog-agent)
- [DoorDash](https://doordash.com)
- [Glean](https://www.glean.com)
- [Google Cloud Robotics Core](https://github.com/googlecloudrobotics/core)
- [gVisor](https://github.com/google/gvisor)
- [Krabka](https://github.com/krabka-io)
- [KubeVirt](https://github.com/kubevirt/kubevirt)
- [Meroton](https://github.com/meroton/buildbar)
- [MetalBear mirrord](https://github.com/metalbear-co/mirrord)
- [Nebius](https://nebius.com)
- [Netflix](https://www.netflix.com)
- [OpenAI](https://openai.com)
- [Perplexity](https://www.perplexity.ai)
- [Physical Intelligence](https://github.com/Physical-Intelligence/rules_layer_optimizer)
- [Pinely](https://pinely.com)
- [Pulumi](https://www.pulumi.com)
- [quarkus-bazel-rules](https://github.com/quarkusio/quarkus-bazel-rules)
- [rules_dotnet](https://github.com/bazel-contrib/rules_dotnet)
- [rules_gitops](https://github.com/adobe/rules_gitops) (Adobe) and [fasterci/rules_gitops](https://github.com/fasterci/rules_gitops)
- [rules_helm](https://github.com/periareon/rules_helm)
- [Scuffle](https://github.com/ScuffleCloud/scuffle)
- [Scythe Robotics](https://www.scytherobotics.com)
- [Sentio](https://github.com/sentioxyz/sentio-core)
- [SoundCloud](https://soundcloud.com)
- [SpaceX](https://www.spacex.com)
- [Spotify](https://www.spotify.com)
- [stackb/jvm_image](https://github.com/stackb/jvm_image)
- [Teapot](https://github.com/teapotovh/teapot)

## Hacking & Contributing

We invite external contributions and are eager to work together with the build systems community. Please refer to the [CONTRIBUTING](/CONTRIBUTING.md) guide to learn more. If you want to check out the code and run a development version, follow the [HACKING](/HACKING.md) guide to get started.

## Acknowledgments

Special thanks to **Sushain Cherivirala** from Stripe for the inspiring BazelCon talk ["Building 1300 Container Images in 4 Minutes"](https://www.youtube.com/watch?v=c-yvIQooOSA). This talk introduced the groundbreaking idea of using the Build Event Service (BES) to sync container images between the remote cache and registry as a side effect. While their implementation was based on the now-archived rules_docker and was never published, it laid the conceptual foundation for pushing images as a side effect of the build in rules_img — either directly from remote-execution actions ([push at build time](docs/push-strategies.md#push-at-build-time)) or via a custom build-event-stream listener (the [BES push strategy](docs/push-strategies.md#bes-push)). Their work demonstrated how to achieve dramatic performance improvements in container image builds at scale, inspiring many of the optimizations in rules_img.

[stargz-snapshotter]: https://github.com/containerd/stargz-snapshotter
[soci-snapshotter]: https://github.com/awslabs/soci-snapshotter
[oci-image-layout]: https://github.com/opencontainers/image-spec/blob/v1.1.1/image-layout.md
