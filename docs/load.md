<!-- Generated with Stardoc: http://skydoc.bazel.build -->

Public API for loading container images into a daemon.

The `image_load` rule creates an executable target that loads container images into a local daemon (containerd, Docker, or Podman).

## Example

```python
load("@rules_img//img:image.bzl", "image_manifest")
load("@rules_img//img:load.bzl", "image_load")
load("@rules_img//img:layer.bzl", "image_layer")

# Create a simple layer
image_layer(
    name = "app_layer",
    srcs = {
        "/app/hello.txt": "hello.txt",
    },
)

# Build an image
image_manifest(
    name = "my_image",
    base = "@alpine",
    layers = [":app_layer"],
)

# Preferred: the same registry/repository/tag split as image_push. The loaded
# image name is reconstructed as "my-registry.example.com/my-app:latest".
image_load(
    name = "load",
    image = ":my_image",
    registry = "my-registry.example.com",
    repository = "my-app",
    tag = "latest",
)

# The rules_oci-compatible form still works: when loading into a daemon the image
# name is just a string, so a single fully-qualified tag (with no
# registry/repository) is used verbatim.
image_load(
    name = "load_legacy",
    image = ":my_image",
    tag = "my-app:latest",
)

# Load with multiple full-reference tags
image_load(
    name = "load_multi",
    image = ":my_image",
    tag_list = ["my-app:latest", "my-app:v1.0.0"],
)

# A registry that includes a port works like any other registry.
image_load(
    name = "load_with_port",
    image = ":my_image",
    registry = "docker.mycompany.tld:1234",
    repository = "my-app",
    tag = "latest",
)
```

Splitting the name into `registry` / `repository` / `tag` is optional and does
not change what a local daemon sees; it just keeps the load target aligned with
a matching `image_push`, making it easy to push the same image to a registry
later.

Then run:
```bash
# Load the image into your local daemon
bazel run //:load
```

## Image names

The loaded image name is exactly the name you configure. `rules_img` does not
apply Docker's reference normalization: nothing is prepended to the name, and
the `library/` namespace of Docker Hub official images is never added, so
`tag = "my-app:latest"` loads an image literally called `my-app:latest`. The one
thing filled in is the tag: a reference written without one is loaded as
`:latest`, because an untagged name is not something `docker load` accepts. A
name that cannot be a valid image reference fails the build rather than being
silently rewritten.

Note that a short name like `my-app:latest` is not a fully-qualified reference.
Tools that insist on one — most notably `docker` with the containerd image
store, which hides images whose name is not canonical — need a name that
includes a registry, e.g. `docker.io/library/my-app:latest` or the
`registry`/`repository` split above.

## Platform Selection

When running the load target, you can use the `--platform` flag to filter which platforms to load from multi-platform images:

```bash
# Load all platforms (default)
bazel run //path/to:load_target

# Load only linux/amd64
bazel run //path/to:load_target -- --platform linux/amd64
```

**Note**: Docker daemon only supports loading a single platform at a time. If multiple platforms are specified with Docker, an error will be returned.

<a id="image_load"></a>

## image_load

<pre>
load("@rules_img//img:load.bzl", "image_load")

image_load(<a href="#image_load-name">name</a>, <a href="#image_load-build_settings">build_settings</a>, <a href="#image_load-daemon">daemon</a>, <a href="#image_load-deploy_tool">deploy_tool</a>, <a href="#image_load-destination_file">destination_file</a>, <a href="#image_load-image">image</a>, <a href="#image_load-registry">registry</a>, <a href="#image_load-repository">repository</a>,
           <a href="#image_load-stamp">stamp</a>, <a href="#image_load-strategy">strategy</a>, <a href="#image_load-tag">tag</a>, <a href="#image_load-tag_file">tag_file</a>, <a href="#image_load-tag_list">tag_list</a>, <a href="#image_load-tool_cfg">tool_cfg</a>, <a href="#image_load-tracks_content">tracks_content</a>)
</pre>

Loads container images into a local daemon (Docker, containerd, or Podman).

This rule creates an executable target that imports OCI images into your local
container runtime. It supports Docker, Podman, and containerd, with intelligent
detection of the best loading method for optimal performance.

Key features:
- **Incremental loading**: Skips blobs that already exist in the daemon
- **Multi-platform support**: Can load entire image indexes or specific platforms
- **Direct containerd integration**: Bypasses Docker for faster imports when possible
- **Platform filtering**: Use `--platform` flag at runtime to select specific platforms

The rule produces an executable that can be run with `bazel run`.

Image names: when loading into a local daemon the image name is ultimately just
a string, so a single fully-qualified `tag` (the rules_oci-compatible form) is
all a daemon needs. The rule also accepts the same `registry` / `repository` /
`tag` split as `image_push`; the loaded name is simply reconstructed as
`{registry}/{repository}:{tag}` (a `registry` may include a port). Splitting it
out is purely a convenience: it keeps the load target aligned with a matching
`image_push` so the same image is easy to push to a registry later.

The resulting name is used verbatim: nothing is prepended to it and no
`library/` namespace is inserted, so `tag = "my-app:latest"` really loads
`my-app:latest`. Only a missing tag is filled in with `:latest`; a name that is
not a valid image reference fails the build.

When the registry and repository are only known at build time, `destination_file`
takes their place: a file containing `{registry}/{repository}`, which puts the
target in the same split form.

Output groups:
- `tarball`: "docker save" compatible tarball with OCI layout (available for both single and multi-platform images).
  For multi-platform images, the first manifest is used as the default in `manifest.json`,
  and all manifests are included in `index.json`.
  With no `tag` at all, its `manifest.json` falls back to a `RepoTags` entry of `image:latest`.
  Alternatively, setting `daemon = "tar"` (or `--@rules_img//img/settings:load_daemon=tar`)
  produces the same format on-the-fly by streaming it to stdout at runtime.

Example:

```python
load("@rules_img//img:load.bzl", "image_load")

# Load using separate registry/repository/tag (same API as image_push).
# The loaded image name is reconstructed as gcr.io/my-project/my-app:latest.
image_load(
    name = "load_app",
    image = ":my_app",  # References an image_manifest
    registry = "gcr.io",
    repository = "my-project/my-app",
    tag = "latest",
)

# Load a multi-platform image with the split API
image_load(
    name = "load_multiarch",
    image = ":my_app_index",  # References an image_index
    registry = "gcr.io",
    repository = "my-project/my-app",
    tag = "latest",
    daemon = "containerd",  # Explicitly use containerd
)

# The rules_oci-compatible form still works: a single fully-qualified tag with no
# registry/repository is used verbatim as the loaded image name.
image_load(
    name = "load_legacy",
    image = ":my_app",
    tag = "my-app:latest",
)

# The registry/repository can also come from a file written by another rule,
# which loads gcr.io/my-project/my-app:latest if that is the file's content.
image_load(
    name = "load_from_destination_file",
    image = ":my_app",
    destination_file = ":destination.txt",
    tag = "latest",
)

# ...including multiple full-reference tags:
image_load(
    name = "load_multi",
    image = ":my_app",
    tag_list = ["my-app:latest", "my-app:v1.0.0", "my-app:stable"],
)

# Load with dynamic tagging (template expansion works with either form)
image_load(
    name = "load_dynamic",
    image = ":my_app",
    tag = "my-app:{{.BUILD_USER}}",  # Template expansion
    build_settings = {
        "BUILD_USER": "//settings:username",
    },
)
```

Runtime usage:
```bash
# Load all platforms
bazel run //path/to:load_app

# Load specific platform only
bazel run //path/to:load_multiarch -- --platform linux/arm64

# Build Docker save tarball
bazel build //path/to:load_app --output_groups=tarball

# Stream tar to stdout (e.g., pipe to another tool)
bazel run //path/to:load_app --@rules_img//img/settings:load_daemon=tar
```

Performance notes:
- When Docker uses containerd storage (Docker 23.0+), images are loaded directly
  into containerd for better performance if the containerd socket is accessible.
- For older Docker versions, falls back to `docker image load` which requires building
  a tar file (slower and limited to single-platform images)
- If `DOCKER_HOST` points at a daemon that is not reachable through a local socket
  (`tcp://`, `ssh://`, ...), the local containerd is skipped and `docker image load`
  is used, since that daemon does not read this machine's containerd content store
- The `--platform` flag filters which platforms are loaded from multi-platform images
- The `tar` daemon streams a unified OCI+Docker tar to stdout without loading into any daemon
- The `containerization` daemon loads incrementally into Apple's container daemon over XPC,
  falling back to `container image load` when the daemon cannot be reached directly

**ATTRIBUTES**


| Name  | Description | Type | Mandatory | Default |
| :------------- | :------------- | :------------- | :------------- | :------------- |
| <a id="image_load-name"></a>name |  A unique name for this target.   | <a href="https://bazel.build/concepts/labels#target-names">Name</a> | required |  |
| <a id="image_load-build_settings"></a>build_settings |  Build settings for template expansion.<br><br>Maps template variable names to string_flag targets. These values can be used in tag attributes using `{{.VARIABLE_NAME}}` syntax (Go template).<br><br>See [template expansion](/docs/templating.md) for more details.   | Dictionary: String -> Label | optional |  `{}`  |
| <a id="image_load-daemon"></a>daemon |  Container daemon to use for loading the image.<br><br>Available options: - **`auto`** (default): Uses the global default setting (usually `docker`) - **`containerd`**: Loads directly into containerd namespace. Supports multi-platform images   and incremental loading. - **`docker`**: Loads via Docker daemon. When Docker uses containerd storage (23.0+),   loads directly into containerd. Otherwise falls back to `docker image load` command which   is slower and limited to single-platform images. - **`podman`**: Loads via Podman daemon using `podman image load` command. Similar to Docker   fallback mode, this is slower than containerd and limited to single-platform images. - **`containerization`**: Loads into Apple's container daemon.   Only blobs missing from its content store are written, then the image is registered in its image store.   Supports multi-platform images and incremental loading. Falls back to `container image load` (which copies   every blob) when the daemon cannot be reached directly or `LOADER_BINARY` is set. - **`tar`**: Does not load into any daemon. Instead, streams the unified OCI+Docker tar to stdout.   Useful for piping to other tools or saving to a file. - **`generic`**: Loads via a custom container runtime. The loader will invoke the command   specified in the `LOADER_BINARY` environment variable with `image load` subcommands. For example,   if `LOADER_BINARY=nerdctl`, it will run `nerdctl image load`.   Requires `LOADER_BINARY` to be set at runtime.<br><br>The best performance is achieved with: - Direct containerd access (daemon = "containerd") - Docker 23.0+ with containerd storage enabled and accessible containerd socket - Apple's container daemon (daemon = "containerization")   | String | optional |  `"auto"`  |
| <a id="image_load-deploy_tool"></a>deploy_tool |  Optional label of a deploy tool target providing `DeployToolInfo` (created with `img_deploy_tool` from `@rules_img//img:deploy_tool.bzl`). When set, overrides `tool_cfg`.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_load-destination_file"></a>destination_file |  File containing the registry and repository as `{registry}/{repository}`.<br><br>An alternative to the `registry` / `repository` attributes for cases where the destination is only known at build time (e.g. written by another rule). The file should contain a single line with the registry and repository separated by the first `/`. For example: `gcr.io/my-project/my-app`.<br><br>The content is read as a literal string without Go template expansion. Trailing newlines and whitespace are stripped.<br><br>Setting it puts the load target in the split form, exactly as if `registry` and `repository` had been set: each entry in `tag` / `tag_list` / `tag_file` is a bare tag and the loaded image name is `{registry}/{repository}:{tag}`.<br><br>Cannot be used together with `registry` or `repository` attributes.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_load-image"></a>image |  Image to load. Should provide ImageManifestInfo or ImageIndexInfo.   | <a href="https://bazel.build/concepts/labels">Label</a> | required |  |
| <a id="image_load-registry"></a>registry |  Registry component of the image name to load.<br><br>Optional. When set, `repository` must also be set, and each entry in `tag` / `tag_list` / `tag_file` is treated as a bare tag: the loaded image name is reconstructed as `{registry}/{repository}:{tag}` (mirroring `image_push`). May include a port (e.g. `docker.mycompany.tld:1234`).<br><br>When omitted but `repository` is set, the global `--@rules_img//img/settings:destination_registry` flag is used as a fallback (again mirroring `image_push`).<br><br>When omitted together with `repository`, the tags are used verbatim as full image references, preserving the `rules_oci`-compatible behavior. In this mode the `destination_registry` fallback does not apply.<br><br>Cannot be used together with `destination_file`, which names both components in a file instead.<br><br>Whichever way the name is put together, it is then used as written: it never goes through Docker's reference normalization (which would add `index.docker.io` and the `library/` namespace), and a name that is not a valid image reference fails the build.<br><br>Subject to [template expansion](/docs/templating.md).   | String | optional |  `""`  |
| <a id="image_load-repository"></a>repository |  Repository component of the image name to load.<br><br>Optional. Must be set together with `registry` (see `registry` for details).<br><br>Subject to [template expansion](/docs/templating.md).   | String | optional |  `""`  |
| <a id="image_load-stamp"></a>stamp |  Controls build stamping for template expansion.<br><br>- **`auto`** (default): Defers to the global `--@rules_img//img/settings:stamp` setting. - **`force`**: Always stamp if templates contain `{{}}` placeholders, ignoring Bazel's `--stamp` flag. - **`disabled`**: Never include stamp information.<br><br>See [template expansion](/docs/templating.md) for available stamp variables.   | String | optional |  `"auto"`  |
| <a id="image_load-strategy"></a>strategy |  Strategy for handling image layers during load.<br><br>Available strategies: - **`auto`** (default): Uses the global default load strategy - **`eager`**: Downloads all layers during the build phase. Ensures all layers are   available locally before running the load command. - **`lazy`**: Downloads layers only when needed during the load operation. More   efficient for large images where some layers might already exist in the daemon.   | String | optional |  `"auto"`  |
| <a id="image_load-tag"></a>tag |  Tag to apply when loading the image.<br><br>Optional - if omitted, the image is loaded without a name.<br><br>When `registry`/`repository` are set, this is a bare tag (e.g. `latest`); otherwise it is a full image reference (e.g. `my-app:latest`) - a reference written without a tag (e.g. `my-app`) is loaded as `my-app:latest`.<br><br>Subject to [template expansion](/docs/templating.md).   | String | optional |  `""`  |
| <a id="image_load-tag_file"></a>tag_file |  File containing newline-delimited tags to apply when loading the image.<br><br>The file should contain one tag per line. Empty lines are ignored. Tags from this file are merged with tags specified via `tag` or `tag_list` attributes.<br><br>Example file content: <pre><code>latest&#10;v1.0.0&#10;stable</code></pre><br><br>Can be combined with `tag` or `tag_list` to merge tags from multiple sources. Each tag is subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_load-tag_list"></a>tag_list |  List of tags to apply when loading the image.<br><br>Useful for applying multiple tags in a single load:<br><br><pre><code class="language-python">tag_list = ["latest", "v1.0.0", "stable"]</code></pre><br><br>Cannot be used together with `tag`. Can be combined with `tag_file` to merge tags from both sources. Each tag is subject to [template expansion](/docs/templating.md).   | List of strings | optional |  `[]`  |
| <a id="image_load-tool_cfg"></a>tool_cfg |  **Experimental**: This attribute may be removed if we find a way to automatically select the correct loader platform based on the context of use. Configuration of the loader executable. By default, the loader executable is always chosen for the host platform, regardless of the value of `--platforms`. Setting this attribute to 'target' makes the loader match the target platform instead. The `"target"` option is useful when the "image_load" target is used as a data dependency of an integration test.<br><br>Available options: - **`host`** (default): Loader executable matches the host platform. - **`target`**: Loader executable matches the target platform(s) specified via `--platforms`.   | String | optional |  `"host"`  |
| <a id="image_load-tracks_content"></a>tracks_content |  When True, the template expansion action depends on the image digest.<br><br>A template string built from a volatile stamp value (e.g. `{{.BUILD_TIMESTAMP}}`) normally freezes on the first build, because Bazel excludes the volatile workspace-status file from the action cache key. With this enabled, the image descriptor becomes an input to the tag-expansion action, so the tag re-stamps whenever the image content (digest) changes, while unchanged content keeps the cached tag.<br><br>The digest is exposed to the `tag` templates as `{{.digest}}`. Referencing the digest in the tag is optional: the re-stamp behavior applies whether or not the tag contains it.   | Boolean | optional |  `False`  |


<a id="image_load_spec"></a>

## image_load_spec

<pre>
load("@rules_img//img:load.bzl", "image_load_spec")

image_load_spec(<a href="#image_load_spec-name">name</a>, <a href="#image_load_spec-build_settings">build_settings</a>, <a href="#image_load_spec-daemon">daemon</a>, <a href="#image_load_spec-destination_file">destination_file</a>, <a href="#image_load_spec-registry">registry</a>, <a href="#image_load_spec-repository">repository</a>, <a href="#image_load_spec-stamp">stamp</a>,
                <a href="#image_load_spec-strategy">strategy</a>, <a href="#image_load_spec-tag">tag</a>, <a href="#image_load_spec-tag_file">tag_file</a>, <a href="#image_load_spec-tag_list">tag_list</a>, <a href="#image_load_spec-tracks_content">tracks_content</a>)
</pre>

Defines load configuration for container images without referencing a specific image.

This rule captures registry, repository, daemon, tag, and strategy settings that
can be attached to `image_manifest` or `image_index` targets via their
`load_specs` attribute.
Template strings using Go template syntax (`{{.VAR}}`) are accepted but not
expanded — expansion happens when the deployment is consumed by the image rule.
Note that the template strings `{{.image_target_package}}` and `{{.image_target_name}}` are especially useful here.

This enables an inverted dependency pattern: instead of `image_load` depending
on the image, the image itself carries its load configuration, making it
directly usable with `multi_deploy`.

Example:

```python
load("@rules_img//img:load.bzl", "image_load_spec")

# Full image reference in a single tag (rules_oci-compatible).
image_load_spec(
    name = "load_config",
    tag = "{{.image_target_package}}/{{.image_target_name}}:latest",
    daemon = "containerd",
)

# Or split into registry/repository/tag (same API as image_push_spec):
image_load_spec(
    name = "load_config_split",
    registry = "gcr.io",
    repository = "my-project/{{.image_target_package}}/{{.image_target_name}}",
    tag = "latest",
    daemon = "containerd",
)

# Or take the registry/repository from a file written by another rule:
image_load_spec(
    name = "load_config_destination_file",
    destination_file = ":destination.txt",
    tag = "latest",
    daemon = "containerd",
)

# Attach to an image:
image_manifest(
    name = "my_app_a",
    base = "@distroless_cc",
    layers = [":app_layer"],
    load_specs = [":load_config"],
)

# Attach to another image:
image_manifest(
    name = "my_app_b",
    base = "@distroless_cc",
    layers = [":app_layer"],
    load_specs = [":load_config"],
)

# Now usable directly in multi_deploy:
multi_deploy(
    name = "deploy",
    operations = [
        ":my_app_a",
        ":my_app_b",
    ],
)
```

**ATTRIBUTES**


| Name  | Description | Type | Mandatory | Default |
| :------------- | :------------- | :------------- | :------------- | :------------- |
| <a id="image_load_spec-name"></a>name |  A unique name for this target.   | <a href="https://bazel.build/concepts/labels#target-names">Name</a> | required |  |
| <a id="image_load_spec-build_settings"></a>build_settings |  Build settings for template expansion.<br><br>Maps template variable names to string_flag targets. These values can be used in tag attributes using `{{.VARIABLE_NAME}}` syntax (Go template).<br><br>See [template expansion](/docs/templating.md) for more details.   | Dictionary: String -> Label | optional |  `{}`  |
| <a id="image_load_spec-daemon"></a>daemon |  Container daemon to use for loading the image.<br><br>Available options: - **`auto`** (default): Uses the global default setting (usually `docker`) - **`containerd`**: Loads directly into containerd namespace. Supports multi-platform images   and incremental loading. - **`docker`**: Loads via Docker daemon. When Docker uses containerd storage (23.0+),   loads directly into containerd. Otherwise falls back to `docker image load` command which   is slower and limited to single-platform images. - **`podman`**: Loads via Podman daemon using `podman image load` command. Similar to Docker   fallback mode, this is slower than containerd and limited to single-platform images. - **`containerization`**: Loads into Apple's container daemon.   Only blobs missing from its content store are written, then the image is registered in its image store.   Supports multi-platform images and incremental loading. Falls back to `container image load` (which copies   every blob) when the daemon cannot be reached directly or `LOADER_BINARY` is set. - **`tar`**: Does not load into any daemon. Instead, streams the unified OCI+Docker tar to stdout.   Useful for piping to other tools or saving to a file. - **`generic`**: Loads via a custom container runtime. The loader will invoke the command   specified in the `LOADER_BINARY` environment variable with `image load` subcommands. For example,   if `LOADER_BINARY=nerdctl`, it will run `nerdctl image load`.   Requires `LOADER_BINARY` to be set at runtime.<br><br>The best performance is achieved with: - Direct containerd access (daemon = "containerd") - Docker 23.0+ with containerd storage enabled and accessible containerd socket - Apple's container daemon (daemon = "containerization")   | String | optional |  `"auto"`  |
| <a id="image_load_spec-destination_file"></a>destination_file |  File containing the registry and repository as `{registry}/{repository}`.<br><br>An alternative to the `registry` / `repository` attributes for cases where the destination is only known at build time (e.g. written by another rule). The file should contain a single line with the registry and repository separated by the first `/`. For example: `gcr.io/my-project/my-app`.<br><br>The content is read as a literal string without Go template expansion. Trailing newlines and whitespace are stripped.<br><br>Setting it puts the load target in the split form, exactly as if `registry` and `repository` had been set: each entry in `tag` / `tag_list` / `tag_file` is a bare tag and the loaded image name is `{registry}/{repository}:{tag}`.<br><br>Cannot be used together with `registry` or `repository` attributes.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_load_spec-registry"></a>registry |  Registry component of the image name to load.<br><br>Optional. When set, `repository` must also be set, and each entry in `tag` / `tag_list` / `tag_file` is treated as a bare tag: the loaded image name is reconstructed as `{registry}/{repository}:{tag}` (mirroring `image_push`). May include a port (e.g. `docker.mycompany.tld:1234`).<br><br>When omitted but `repository` is set, the global `--@rules_img//img/settings:destination_registry` flag is used as a fallback (again mirroring `image_push`).<br><br>When omitted together with `repository`, the tags are used verbatim as full image references, preserving the `rules_oci`-compatible behavior. In this mode the `destination_registry` fallback does not apply.<br><br>Cannot be used together with `destination_file`, which names both components in a file instead.<br><br>Whichever way the name is put together, it is then used as written: it never goes through Docker's reference normalization (which would add `index.docker.io` and the `library/` namespace), and a name that is not a valid image reference fails the build.<br><br>Subject to [template expansion](/docs/templating.md).   | String | optional |  `""`  |
| <a id="image_load_spec-repository"></a>repository |  Repository component of the image name to load.<br><br>Optional. Must be set together with `registry` (see `registry` for details).<br><br>Subject to [template expansion](/docs/templating.md).   | String | optional |  `""`  |
| <a id="image_load_spec-stamp"></a>stamp |  Controls build stamping for template expansion.<br><br>- **`auto`** (default): Defers to the global `--@rules_img//img/settings:stamp` setting. - **`force`**: Always stamp if templates contain `{{}}` placeholders, ignoring Bazel's `--stamp` flag. - **`disabled`**: Never include stamp information.<br><br>See [template expansion](/docs/templating.md) for available stamp variables.   | String | optional |  `"auto"`  |
| <a id="image_load_spec-strategy"></a>strategy |  Strategy for handling image layers during load.<br><br>Available strategies: - **`auto`** (default): Uses the global default load strategy - **`eager`**: Downloads all layers during the build phase. Ensures all layers are   available locally before running the load command. - **`lazy`**: Downloads layers only when needed during the load operation. More   efficient for large images where some layers might already exist in the daemon.   | String | optional |  `"auto"`  |
| <a id="image_load_spec-tag"></a>tag |  Tag to apply when loading the image.<br><br>Optional - if omitted, the image is loaded without a name.<br><br>When `registry`/`repository` are set, this is a bare tag (e.g. `latest`); otherwise it is a full image reference (e.g. `my-app:latest`) - a reference written without a tag (e.g. `my-app`) is loaded as `my-app:latest`.<br><br>Subject to [template expansion](/docs/templating.md).   | String | optional |  `""`  |
| <a id="image_load_spec-tag_file"></a>tag_file |  File containing newline-delimited tags to apply when loading the image.<br><br>The file should contain one tag per line. Empty lines are ignored. Tags from this file are merged with tags specified via `tag` or `tag_list` attributes.<br><br>Example file content: <pre><code>latest&#10;v1.0.0&#10;stable</code></pre><br><br>Can be combined with `tag` or `tag_list` to merge tags from multiple sources. Each tag is subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_load_spec-tag_list"></a>tag_list |  List of tags to apply when loading the image.<br><br>Useful for applying multiple tags in a single load:<br><br><pre><code class="language-python">tag_list = ["latest", "v1.0.0", "stable"]</code></pre><br><br>Cannot be used together with `tag`. Can be combined with `tag_file` to merge tags from both sources. Each tag is subject to [template expansion](/docs/templating.md).   | List of strings | optional |  `[]`  |
| <a id="image_load_spec-tracks_content"></a>tracks_content |  When True, the template expansion action depends on the image digest.<br><br>A template string built from a volatile stamp value (e.g. `{{.BUILD_TIMESTAMP}}`) normally freezes on the first build, because Bazel excludes the volatile workspace-status file from the action cache key. With this enabled, the image descriptor becomes an input to the tag-expansion action, so the tag re-stamps whenever the image content (digest) changes, while unchanged content keeps the cached tag.<br><br>The digest is exposed to the `tag` templates as `{{.digest}}`. Referencing the digest in the tag is optional: the re-stamp behavior applies whether or not the tag contains it.   | Boolean | optional |  `False`  |


