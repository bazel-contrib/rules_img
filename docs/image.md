<!-- Generated with Stardoc: http://skydoc.bazel.build -->

Rules to build container images from layers.

Use `image_from_binary` to package any `*_binary` target into a container image,
`image_manifest` to create a single-platform container image from layers,
and `image_index` to compose a multi-platform container image index.

`INHERIT_FROM_BASE` is a sentinel that can be used as (or inside) the `user`,
`working_dir`, `stop_signal`, `entrypoint`, and `cmd` attributes of
`image_manifest` / `image_from_binary` to explicitly inherit that config field
from the base image.

<a id="image_index"></a>

## image_index

<pre>
load("@rules_img//img:image.bzl", "image_index")

image_index(<a href="#image_index-name">name</a>, <a href="#image_index-annotations">annotations</a>, <a href="#image_index-annotations_file">annotations_file</a>, <a href="#image_index-automatic_referrers">automatic_referrers</a>, <a href="#image_index-build_settings">build_settings</a>,
            <a href="#image_index-index_platform">index_platform</a>, <a href="#image_index-load_specs">load_specs</a>, <a href="#image_index-manifests">manifests</a>, <a href="#image_index-platforms">platforms</a>, <a href="#image_index-push_specs">push_specs</a>, <a href="#image_index-stamp">stamp</a>, <a href="#image_index-subject">subject</a>)
</pre>

Creates a multi-platform OCI image index from platform-specific manifests.

This rule combines multiple single-platform images (created by image_manifest) into
a multi-platform image index. The index allows container runtimes to automatically
select the appropriate image for their platform.

The rule supports two usage patterns:
1. Explicit manifests: Provide pre-built manifests for each platform
2. Platform transitions: Provide one manifest target and a list of platforms

The rule produces:
- OCI image index JSON file
- An optional OCI layout directory or tar (via output groups)
- ImageIndexInfo provider for use by image_push

Example (explicit manifests):

```python
image_index(
    name = "multiarch_app",
    manifests = [
        ":app_linux_amd64",
        ":app_linux_arm64",
        ":app_darwin_amd64",
    ],
)
```

Example (platform transitions):
```python
image_index(
    name = "multiarch_app",
    manifests = [":app"],
    platforms = [
        "//platform:linux-x86_64",
        "//platform:linux-aarch64",
    ],
)
```

Output groups:
- `digest`: Digest of the image (sha256:...)
- `root_blob`: The index JSON blob file
- `oci_layout`: Complete OCI layout directory with all platform blobs
- `oci_tarball`: OCI layout packaged as a tar file for downstream use
- `sparse_oci_layout`: Sparse OCI layout directory (without layer blobs, only layer descriptors)

**ATTRIBUTES**


| Name  | Description | Type | Mandatory | Default |
| :------------- | :------------- | :------------- | :------------- | :------------- |
| <a id="image_index-name"></a>name |  A unique name for this target.   | <a href="https://bazel.build/concepts/labels#target-names">Name</a> | required |  |
| <a id="image_index-annotations"></a>annotations |  Arbitrary metadata for the image index.<br><br>Subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `{}`  |
| <a id="image_index-annotations_file"></a>annotations_file |  File containing annotations for the image index, as JSON or newline-delimited text.<br><br>The file is parsed in one of the following formats, auto-detected from its contents:<br><br>- JSON object with string values: `{"key": "value"}` - JSON object with list values: `{"key": ["value1", "value2"]}` (the last value wins) - JSON array of `KEY=VALUE` strings: `["key=value"]` - newline-delimited `KEY=VALUE` text (one per line; blank lines and `#` comments are ignored)<br><br>Values in JSON objects are used verbatim, so they can encode arbitrary strings including values that contain `=`, spaces, or newlines. The `KEY=VALUE` forms (JSON array and text) split on the first `=` and trim surrounding whitespace from the key and value.<br><br>Annotations from this file are merged with annotations specified via the `annotations` attribute. Values from the file take precedence over the `annotations` attribute for matching keys.<br><br>Example file content: <pre><code>version=1.0.0&#10;build.date=2024-01-15&#10;source.url=https://github.com/...</code></pre><br><br>Each annotation is subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_index-automatic_referrers"></a>automatic_referrers |  Whether to generate automatic referrers (such as an SBOM) for this image.<br><br>Automatic referrers are only generated when an automatic referrers toolchain is registered (for example `@rules_img_sbom//toolchains:cyclonedx`); without one, this attribute has no effect.<br><br>* **`auto`** (default): generate them for container images. An `image_manifest` that   describes an artifact rather than a container image (it sets `artifact_type`, `subject` or   `config_media_type`, like a Helm chart or an SBOM) gets none. * **`enabled`**: always generate them. * **`disabled`**: never generate them, for example for an ORAS artifact or a Helm chart   built from regular layers.<br><br>See [supply chain security](/docs/supply-chain.md).   | String | optional |  `"auto"`  |
| <a id="image_index-build_settings"></a>build_settings |  Build settings for template expansion.<br><br>Maps template variable names to string_flag targets. These values can be used in the annotations attribute using `{{.VARIABLE_NAME}}` syntax (Go template).<br><br>Example: <pre><code class="language-python">build_settings = {&#10;    "REGISTRY": "//settings:docker_registry",&#10;    "VERSION": "//settings:app_version",&#10;}</code></pre><br><br>See [template expansion](/docs/templating.md) for more details.   | Dictionary: String -> Label | optional |  `{}`  |
| <a id="image_index-index_platform"></a>index_platform |  The platform this index is configured on when it has `platforms`.<br><br>- **`auto`** (default): defers to the global `--@rules_img//img/settings:index_platform` setting, which defaults to `inherited`. - **`inherited`**: the platform it is reached from. An index used as the `base` of an image is configured on the platform of each manifest that uses it, so its attributes can `select()` on that platform. - **`multiarch`**: `@rules_img//img/private/platforms:multiarch`, a platform with no constraints. An index used as the `base` of several images, or of an image built for several platforms, is then configured and analyzed once. Its manifests are still built for each of `platforms`.<br><br>Under `multiarch`, the index's own attributes are resolved on that platform:<br><br>- a `select()` on the target platform, including in `platforms`, takes its `//conditions:default` branch, or fails analysis without one; - `target_compatible_with` that names platform constraints, such as `@platforms//os:linux`, makes the index incompatible, and so everything that depends on it; - dependencies outside `manifests`, such as `subject`, `push_specs` and `load_specs`, are configured on that platform too, so an `image_manifest` among them needs its own `platform`.<br><br>Has no effect on an index without `platforms`.   | String | optional |  `"auto"`  |
| <a id="image_index-load_specs"></a>load_specs |  Load configurations to produce DeployInfo for this image index.<br><br>Each entry should be an `image_load_spec` target (providing `LoadConfigInfo`). When set (together with or without `push_specs`), this rule additionally returns `DeployInfo`, making it directly usable as an operation in `multi_deploy`.   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `[]`  |
| <a id="image_index-manifests"></a>manifests |  List of manifests for specific platforms.   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `[]`  |
| <a id="image_index-platforms"></a>platforms |  (Optional) list of target platforms to build the manifest for. Uses a split transition. If specified, the 'manifests' attribute should contain exactly one manifest.   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `[]`  |
| <a id="image_index-push_specs"></a>push_specs |  Push configurations to produce DeployInfo for this image index.<br><br>Each entry should be an `image_push_spec` target (providing `PushConfigInfo`). When set (together with or without `load_specs`), this rule additionally returns `DeployInfo`, making it directly usable as an operation in `multi_deploy`.<br><br>For multi-platform pushes, `manifest_tags` on the push spec are expanded per child manifest with platform variables (`{{.os}}`, `{{.architecture}}`, etc.).   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `[]`  |
| <a id="image_index-stamp"></a>stamp |  Controls build stamping for template expansion.<br><br>- **`auto`** (default): Defers to the global `--@rules_img//img/settings:stamp` setting. - **`force`**: Always stamp if templates contain `{{}}` placeholders, ignoring Bazel's `--stamp` flag. - **`disabled`**: Never include stamp information.<br><br>See [template expansion](/docs/templating.md) for available stamp variables.   | String | optional |  `"auto"`  |
| <a id="image_index-subject"></a>subject |  Optional subject for the index.<br><br>Sets the `subject` field in the OCI index, which is a descriptor pointing to another manifest or index. This is used for establishing referrer relationships, such as attaching SBOMs, signatures, or attestations to an existing image.<br><br>The target must provide either ImageManifestInfo or ImageIndexInfo.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |


<a id="image_manifest"></a>

## image_manifest

<pre>
load("@rules_img//img:image.bzl", "image_manifest")

image_manifest(<a href="#image_manifest-name">name</a>, <a href="#image_manifest-annotations">annotations</a>, <a href="#image_manifest-annotations_file">annotations_file</a>, <a href="#image_manifest-artifact_type">artifact_type</a>, <a href="#image_manifest-automatic_referrers">automatic_referrers</a>, <a href="#image_manifest-base">base</a>,
               <a href="#image_manifest-build_settings">build_settings</a>, <a href="#image_manifest-cmd">cmd</a>, <a href="#image_manifest-config_fragment">config_fragment</a>, <a href="#image_manifest-config_media_type">config_media_type</a>, <a href="#image_manifest-created">created</a>, <a href="#image_manifest-created_timestamp">created_timestamp</a>,
               <a href="#image_manifest-entrypoint">entrypoint</a>, <a href="#image_manifest-env">env</a>, <a href="#image_manifest-env_file">env_file</a>, <a href="#image_manifest-label_files">label_files</a>, <a href="#image_manifest-labels">labels</a>, <a href="#image_manifest-layers">layers</a>, <a href="#image_manifest-load_specs">load_specs</a>, <a href="#image_manifest-omit_media_type">omit_media_type</a>,
               <a href="#image_manifest-omit_platform">omit_platform</a>, <a href="#image_manifest-platform">platform</a>, <a href="#image_manifest-push_specs">push_specs</a>, <a href="#image_manifest-soci">soci</a>, <a href="#image_manifest-soci_min_layer_size">soci_min_layer_size</a>, <a href="#image_manifest-soci_span_size">soci_span_size</a>, <a href="#image_manifest-stamp">stamp</a>,
               <a href="#image_manifest-stamp_created">stamp_created</a>, <a href="#image_manifest-stop_signal">stop_signal</a>, <a href="#image_manifest-subject">subject</a>, <a href="#image_manifest-user">user</a>, <a href="#image_manifest-working_dir">working_dir</a>)
</pre>

Builds a single-platform OCI container image from a set of layers.

This rule assembles container images by combining:
- Optional base image layers (from another image_manifest or image_index)
- Additional layers created by image_layer rules
- Image configuration (entrypoint, environment, labels, etc.)

The rule produces:
- OCI manifest and config JSON files
- An optional OCI layout directory or tar (via output groups)
- ImageManifestInfo provider for use by image_index or image_push

Example:

```python
image_manifest(
    name = "my_app",
    base = "@distroless_cc",
    layers = [
        ":app_layer",
        ":config_layer",
    ],
    entrypoint = ["/usr/bin/app"],
    env = {
        "APP_ENV": "production",
    },
)
```

Output groups:
- `descriptor`: OCI descriptor JSON file
- `digest`: Digest of the image (sha256:...)
- `root_blob`: The manifest JSON blob file
- `oci_layout`: Complete OCI layout directory with blobs
- `oci_tarball`: OCI layout packaged as a tar file for downstream use
- `sparse_oci_layout`: Sparse OCI layout directory (without layer blobs, only layer descriptors)
- `mtree`: a single [mtree](https://man.freebsd.org/cgi/man.cgi?mtree(5)) text file describing the
  image's filesystem, merged (in layer order) from per-layer mtrees. Layers built by rules_img layer
  rules reuse their own `mtree`; for any other layer -- pulled/imported base-image layers, or raw
  tars added directly via `DefaultInfo` -- an mtree is rendered on the fly from the layer's tar blob.
  A layer is skipped on a best-effort basis only when its blob is unavailable (shallow/lazy layers)
  or is not a tar (empty layers, non-tar artifact blobs), so a skipped layer means the merged mtree
  reflects only a subset of the image. Only produced when at least one layer contributes an `mtree`.

**ATTRIBUTES**


| Name  | Description | Type | Mandatory | Default |
| :------------- | :------------- | :------------- | :------------- | :------------- |
| <a id="image_manifest-name"></a>name |  A unique name for this target.   | <a href="https://bazel.build/concepts/labels#target-names">Name</a> | required |  |
| <a id="image_manifest-annotations"></a>annotations |  This field contains arbitrary metadata for the manifest.<br><br>Subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `{}`  |
| <a id="image_manifest-annotations_file"></a>annotations_file |  File containing annotations for the manifest, as JSON or newline-delimited text.<br><br>The file is parsed in one of the following formats, auto-detected from its contents:<br><br>- JSON object with string values: `{"key": "value"}` - JSON object with list values: `{"key": ["value1", "value2"]}` (the last value wins) - JSON array of `KEY=VALUE` strings: `["key=value"]` - newline-delimited `KEY=VALUE` text (one per line; blank lines and `#` comments are ignored)<br><br>Values in JSON objects are used verbatim, so they can encode arbitrary strings including values that contain `=`, spaces, or newlines. The `KEY=VALUE` forms (JSON array and text) split on the first `=` and trim surrounding whitespace from the key and value.<br><br>Annotations from this file are merged with annotations specified via the `annotations` attribute. Values from the file take precedence over the `annotations` attribute for matching keys.<br><br>Example file content: <pre><code>version=1.0.0&#10;build.date=2024-01-15&#10;source.url=https://github.com/...</code></pre><br><br>Each annotation is subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_manifest-artifact_type"></a>artifact_type |  Optional IANA media type of the artifact when the manifest is used for an artifact.<br><br>This sets the `artifactType` field in the OCI manifest, as defined in the [OCI Image Spec](https://github.com/opencontainers/image-spec/blob/main/manifest.md#image-manifest-property-descriptions).<br><br>Common values include `application/vnd.cncf.helm.chart.v1` for Helm charts or `application/spdx+json` for SPDX SBOMs.   | String | optional |  `""`  |
| <a id="image_manifest-automatic_referrers"></a>automatic_referrers |  Whether to generate automatic referrers (such as an SBOM) for this image.<br><br>Automatic referrers are only generated when an automatic referrers toolchain is registered (for example `@rules_img_sbom//toolchains:cyclonedx`); without one, this attribute has no effect.<br><br>* **`auto`** (default): generate them for container images. An `image_manifest` that   describes an artifact rather than a container image (it sets `artifact_type`, `subject` or   `config_media_type`, like a Helm chart or an SBOM) gets none. * **`enabled`**: always generate them. * **`disabled`**: never generate them, for example for an ORAS artifact or a Helm chart   built from regular layers.<br><br>See [supply chain security](/docs/supply-chain.md).   | String | optional |  `"auto"`  |
| <a id="image_manifest-base"></a>base |  Base image to inherit layers from. Should provide ImageManifestInfo or ImageIndexInfo.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_manifest-build_settings"></a>build_settings |  Build settings for template expansion.<br><br>Maps template variable names to string_flag targets. These values can be used in env, labels, and annotations attributes using `{{.VARIABLE_NAME}}` syntax (Go template).<br><br>Example: <pre><code class="language-python">build_settings = {&#10;    "REGISTRY": "//settings:docker_registry",&#10;    "VERSION": "//settings:app_version",&#10;}</code></pre><br><br>See [template expansion](/docs/templating.md) for more details.   | Dictionary: String -> Label | optional |  `{}`  |
| <a id="image_manifest-cmd"></a>cmd |  Default arguments to the entrypoint of the container. These values act as defaults and may be replaced by any specified when creating a container. If an Entrypoint value is not specified, then the first entry of the Cmd array SHOULD be interpreted as the executable to run.<br><br>Defaults to `[INHERIT_FROM_BASE]`: the value is inherited from the base image (or, for `image_from_binary`, from the packaged binary's `args`). Set it to an explicit list to override, or to `[]` to unset it. An `INHERIT_FROM_BASE` item inside the list is replaced in place by the base image's cmd, so `[INHERIT_FROM_BASE, "--flag"]` appends `"--flag"` to it.   | List of strings | optional |  `["<inherit from base>"]`  |
| <a id="image_manifest-config_fragment"></a>config_fragment |  Optional JSON file containing a partial OCI image config, which will be used as a base for the final image config.<br><br>For OCI image configuration fields such as exposed ports or volumes, the JSON should use the top-level `config` object:<br><br><pre><code class="language-json">{&#10;  "config": {&#10;    "ExposedPorts": {&#10;      "8080/tcp": {}&#10;    }&#10;  }&#10;}</code></pre><br><br>When config_media_type is set to a non-OCI type (e.g. Helm), this file is used as the entire config blob as-is.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_manifest-config_media_type"></a>config_media_type |  Override the config blob media type.<br><br>When set to "application/vnd.oci.empty.v1+json", config_fragment is optional. If omitted, an empty JSON config descriptor is produced automatically with the content inlined as data (`"data": "e30="`).<br><br>For other non-OCI types (e.g. "application/vnd.cncf.helm.config.v1+json" for Helm charts), config_fragment is required and used verbatim as the config blob (no OCI image structure).   | String | optional |  `""`  |
| <a id="image_manifest-created"></a>created |  Optional file containing a datetime string (RFC 3339 format) for when the image was created.<br><br>This is commonly used with Bazel's stamping mechanism to embed the build timestamp.<br><br>Mutually exclusive with `created_timestamp`. Takes precedence over `stamp_created`.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_manifest-created_timestamp"></a>created_timestamp |  Optional datetime string (RFC 3339 format) for when the image was created.<br><br>Subject to [template expansion](/docs/templating.md), so the timestamp can come from a stamp value. `{{.BUILD_TIMESTAMP_RFC3339}}` is Bazel's build time, converted from the volatile `BUILD_TIMESTAMP` workspace status value:<br><br><pre><code class="language-python">image_manifest(&#10;    name = "my_app",&#10;    created_timestamp = "{{.BUILD_TIMESTAMP_RFC3339}}",  # same as stamp_created = "enabled"&#10;    layers = [":app_layer"],&#10;)</code></pre><br><br>If the expanded value is empty -- which is what happens when stamping is inactive -- the `created` field is left unset, keeping the image reproducible.<br><br>Mutually exclusive with `created`.   | String | optional |  `""`  |
| <a id="image_manifest-entrypoint"></a>entrypoint |  A list of arguments to use as the command to execute when the container starts. These values act as defaults and may be replaced by an entrypoint specified when creating a container.<br><br>Defaults to `[INHERIT_FROM_BASE]`: the entrypoint is inherited from the base image (or, for `image_from_binary`, from the packaged binary). Set it to an explicit list to override, or to `[]` to unset it. An `INHERIT_FROM_BASE` item inside the list is replaced in place by the base image's entrypoint, so `[INHERIT_FROM_BASE, "--flag"]` appends `"--flag"` to it.   | List of strings | optional |  `["<inherit from base>"]`  |
| <a id="image_manifest-env"></a>env |  Default environment variables to set when starting a container based on this image.<br><br>Subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `{}`  |
| <a id="image_manifest-env_file"></a>env_file |  File containing environment variables to set when starting a container based on this image.<br><br>The file may be JSON or newline-delimited text, auto-detected from its contents:<br><br>- JSON object with string values: `{"KEY": "value"}` - JSON object with list values: `{"KEY": ["value1", "value2"]}` (the last value wins) - JSON array of `KEY=VALUE` strings: `["KEY=value"]` - newline-delimited `KEY=VALUE` text (one per line; blank lines and `#` comments are ignored)<br><br>Values in JSON objects are used verbatim and may contain `=`, spaces, or newlines. The `KEY=VALUE` forms split on the first `=` and trim surrounding whitespace.<br><br>Values from the `env` attribute (or expanded templates) take precedence over the file.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_manifest-label_files"></a>label_files |  Files containing labels for the image config, as JSON or newline-delimited text.<br><br>Each file is parsed in one of the following formats, auto-detected from its contents:<br><br>- JSON object with string values: `{"key": "value"}` - JSON object with list values: `{"key": ["value1", "value2"]}` (the last value wins) - JSON array of `KEY=VALUE` strings: `["key=value"]` - newline-delimited `KEY=VALUE` text (one per line; blank lines and `#` comments are ignored)<br><br>Values in JSON objects are used verbatim, so they can encode arbitrary strings including values that contain `=`, spaces, or newlines. The `KEY=VALUE` forms (JSON array and text) split on the first `=` and trim surrounding whitespace from the key and value.<br><br>Labels from these files are merged together, and then merged with labels specified via the `labels` attribute. Values from files take precedence over the `labels` attribute for matching keys.<br><br>Example file content: <pre><code>org.opencontainers.image.version=1.0.0&#10;org.opencontainers.image.authors=team@example.com</code></pre><br><br>Each label value is subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `[]`  |
| <a id="image_manifest-labels"></a>labels |  This field contains arbitrary metadata for the container.<br><br>Subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `{}`  |
| <a id="image_manifest-layers"></a>layers |  Layers to include in the image. Either a LayersInfo provider or a DefaultInfo with tar files.   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `[]`  |
| <a id="image_manifest-load_specs"></a>load_specs |  Load configurations to produce DeployInfo for this image.<br><br>Each entry should be an `image_load_spec` target (providing `LoadConfigInfo`). When set (together with or without `push_specs`), this rule additionally returns `DeployInfo`, making it directly usable as an operation in `multi_deploy`.<br><br>Example: <pre><code class="language-python">image_load_spec(&#10;    name = "load_config",&#10;    tag = "my-app:latest",&#10;)&#10;&#10;image_manifest(&#10;    name = "my_app",&#10;    base = "@distroless_cc",&#10;    layers = [":app_layer"],&#10;    load_specs = [":load_config"],&#10;)&#10;&#10;multi_deploy(&#10;    name = "deploy",&#10;    operations = [":my_app"],&#10;)</code></pre>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `[]`  |
| <a id="image_manifest-omit_media_type"></a>omit_media_type |  Leave the top-level `mediaType` field out of the manifest.<br><br>The OCI image spec says a manifest SHOULD set `mediaType`, so keep the default unless the manifest has to be byte-identical to one written by a tool that omits the field. `helm push` is one: a Helm chart manifest whose config, layers and annotations match Helm's gets the digest Helm pushes only when this attribute is set.<br><br>Only the manifest bytes change. The manifest's descriptor, its entries in an `image_index` or OCI layout, and the `Content-Type` sent to a registry keep `application/vnd.oci.image.manifest.v1+json`.<br><br>Example: <pre><code class="language-python">image_manifest(&#10;    name = "chart",&#10;    config_fragment = ":chart_config.json",&#10;    config_media_type = "application/vnd.cncf.helm.config.v1+json",&#10;    layers = [":chart_layer"],&#10;    omit_media_type = True,&#10;)</code></pre>   | Boolean | optional |  `False`  |
| <a id="image_manifest-omit_platform"></a>omit_platform |  Leave the platform out of this manifest's descriptor.<br><br>By default, the descriptor advertises the platform the manifest was built for, which is what lets an `image_index` pick the right manifest per platform.<br><br>Set this for a manifest that describes an artifact rather than a container image -- an ORAS artifact, a Helm chart, an SBOM. Such a manifest has no platform of its own, so the descriptor would fall back to whatever platform the build happened to target (the host platform, unless `platform` is set). In an index, that is both misleading -- a runtime may resolve the index to the artifact instead of the image -- and non-reproducible, since the index digest then depends on the machine that ran the build.<br><br>Only the descriptor is affected: the image config still records its os and architecture.<br><br>Example: <pre><code class="language-python">image_manifest(&#10;    name = "sbom",&#10;    artifact_type = "application/spdx+json",&#10;    config_media_type = "application/vnd.oci.empty.v1+json",&#10;    layers = [":sbom_layer"],&#10;    omit_platform = True,&#10;)</code></pre>   | Boolean | optional |  `False`  |
| <a id="image_manifest-platform"></a>platform |  Optional target platform to build this manifest for.<br><br>When specified, the image will be built for the provided platform regardless of the current build configuration. This enables building single-platform images for specific architectures.<br><br>Example: <pre><code class="language-python">image_manifest(&#10;    name = "app_arm64",&#10;    platform = "//platforms:linux_arm64",&#10;    base = "@ubuntu",&#10;    layers = [":app_layer"],&#10;)</code></pre>   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_manifest-push_specs"></a>push_specs |  Push configurations to produce DeployInfo for this image.<br><br>Each entry should be an `image_push_spec` target (providing `PushConfigInfo`). When set (together with or without `load_specs`), this rule additionally returns `DeployInfo`, making it directly usable as an operation in `multi_deploy`.<br><br>Example: <pre><code class="language-python">image_push_spec(&#10;    name = "push_config",&#10;    registry = "gcr.io",&#10;    repository = "my-project/my-app",&#10;    tag = "latest",&#10;)&#10;&#10;image_manifest(&#10;    name = "my_app",&#10;    base = "@distroless_cc",&#10;    layers = [":app_layer"],&#10;    push_specs = [":push_config"],&#10;)&#10;&#10;multi_deploy(&#10;    name = "deploy",&#10;    operations = [":my_app"],&#10;)</code></pre>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `[]`  |
| <a id="image_manifest-soci"></a>soci |  Whether to build a SOCI Index Manifest v2 for this image.<br><br>- **`auto`** (default): defers to the global `--@rules_img//img/settings:soci` setting. - **`enabled`**: build a SOCI index. Each gzip layer's ztoc is reused from the layer   (when the layer emitted one) or generated on the fly; the image manifest gains a   `com.amazon.soci.index-digest` annotation (which changes its digest). For lazy   pulling with soci-snapshotter to work end-to-end, wrap the image in an `image_index`   (which emits the OCI-index cross-reference entry). See [SOCI](/docs/soci.md). - **`disabled`**: never build a SOCI index.   | String | optional |  `"auto"`  |
| <a id="image_manifest-soci_min_layer_size"></a>soci_min_layer_size |  Layers smaller than this many bytes are omitted from the SOCI index. -1 (default) uses the global //img/settings:soci_min_layer_size.   | Integer | optional |  `-1`  |
| <a id="image_manifest-soci_span_size"></a>soci_span_size |  Span size (uncompressed bytes between ztoc checkpoints). -1 (default) uses the global //img/settings:soci_span_size.   | Integer | optional |  `-1`  |
| <a id="image_manifest-stamp"></a>stamp |  Controls build stamping for template expansion.<br><br>- **`auto`** (default): Defers to the global `--@rules_img//img/settings:stamp` setting. - **`force`**: Always stamp if templates contain `{{}}` placeholders, ignoring Bazel's `--stamp` flag. - **`disabled`**: Never include stamp information.<br><br>See [template expansion](/docs/templating.md) for available stamp variables.   | String | optional |  `"auto"`  |
| <a id="image_manifest-stamp_created"></a>stamp_created |  Whether to stamp the image config's `created` timestamp with Bazel's build time.<br><br>Shorthand for `created_timestamp = "{{.BUILD_TIMESTAMP_RFC3339}}"`.<br><br>- **`auto`** (default): defers to the global `--@rules_img//img/settings:stamp_created`   setting, which itself defaults to `disabled`. - **`enabled`**: set the config's `created` field to the build time. Since `BUILD_TIMESTAMP`   is a volatile workspace status value, this is best-effort: it makes the image   non-reproducible, and the timestamp only refreshes when the image is rebuilt for   other reasons (see [templating](/docs/templating.md)). Requires stamping to be   active (Bazel's `--stamp`, or `stamp = "force"`); without it the field stays unset. - **`disabled`**: never stamp the `created` field.<br><br>Ignored when `created` or `created_timestamp` is set.   | String | optional |  `"auto"`  |
| <a id="image_manifest-stop_signal"></a>stop_signal |  This field contains the system call signal that will be sent to the container to exit. The signal can be a signal name in the format SIGNAME, for instance SIGKILL or SIGRTMIN+3.<br><br>Defaults to `INHERIT_FROM_BASE`: the value is inherited from the base image. Set it to an explicit value to override, or to `""` to unset it (do not inherit from the base).   | String | optional |  `"<inherit from base>"`  |
| <a id="image_manifest-subject"></a>subject |  Optional subject for the manifest.<br><br>Sets the `subject` field in the OCI manifest, which is a descriptor pointing to another manifest or index. This is used for establishing referrer relationships, such as attaching SBOMs, signatures, or attestations to an existing image.<br><br>The target must provide either ImageManifestInfo or ImageIndexInfo.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_manifest-user"></a>user |  The username or UID which is a platform-specific structure that allows specific control over which user the process run as. This acts as a default value to use when the value is not specified when creating a container.<br><br>Defaults to `INHERIT_FROM_BASE`: the value is inherited from the base image. Set it to an explicit value to override, or to `""` to unset it (do not inherit from the base).   | String | optional |  `"<inherit from base>"`  |
| <a id="image_manifest-working_dir"></a>working_dir |  Sets the current working directory of the entrypoint process in the container. This value acts as a default and may be replaced by a working directory specified when creating a container.<br><br>Defaults to `INHERIT_FROM_BASE`: the value is inherited from the base image (or, for `image_from_binary`, from the packaged binary). Set it to an explicit value to override, or to `""` to unset it (do not inherit from the base).   | String | optional |  `"<inherit from base>"`  |


<a id="image_optimize"></a>

## image_optimize

<pre>
load("@rules_img//img:image.bzl", "image_optimize")

image_optimize(<a href="#image_optimize-name">name</a>, <a href="#image_optimize-compress">compress</a>, <a href="#image_optimize-estargz">estargz</a>, <a href="#image_optimize-image">image</a>, <a href="#image_optimize-zstd_chunked">zstd_chunked</a>)
</pre>

Rewrites every available layer in an image manifest or image index.

This rule applies image-wide layer transformations, such as recompressing every
layer as eStargz. It is intentionally explicit because it requires every input
layer blob to be available to Bazel. Images that were pulled shallowly will fail
analysis instead of downloading missing base-image layers.

Example:

```python
load("@rules_img//img:image.bzl", "image_optimize")

image_optimize(
    name = "base_estargz",
    image = "@ubuntu//:image",
    estargz = "enabled",
)
```

**ATTRIBUTES**


| Name  | Description | Type | Mandatory | Default |
| :------------- | :------------- | :------------- | :------------- | :------------- |
| <a id="image_optimize-name"></a>name |  A unique name for this target.   | <a href="https://bazel.build/concepts/labels#target-names">Name</a> | required |  |
| <a id="image_optimize-compress"></a>compress |  Compression algorithm to use for rewritten layers. If set to 'auto', uses the global default compression setting.   | String | optional |  `"auto"`  |
| <a id="image_optimize-estargz"></a>estargz |  Whether to rewrite layers using eStargz. If set to 'auto', uses the global default eStargz setting.   | String | optional |  `"auto"`  |
| <a id="image_optimize-image"></a>image |  Image manifest or image index to optimize. All layer blobs must be available.   | <a href="https://bazel.build/concepts/labels">Label</a> | required |  |
| <a id="image_optimize-zstd_chunked"></a>zstd_chunked |  Whether to rewrite layers using zstd:chunked. If set to 'auto', uses the global default zstd_chunked setting. Requires zstd compression and cannot be combined with estargz.   | String | optional |  `"auto"`  |


<a id="image_from_binary"></a>

## image_from_binary

<pre>
load("@rules_img//img:image.bzl", "image_from_binary")

image_from_binary(*, <a href="#image_from_binary-name">name</a>, <a href="#image_from_binary-annotations">annotations</a>, <a href="#image_from_binary-annotations_file">annotations_file</a>, <a href="#image_from_binary-artifact_type">artifact_type</a>, <a href="#image_from_binary-aspect_hints">aspect_hints</a>,
                  <a href="#image_from_binary-automatic_referrers">automatic_referrers</a>, <a href="#image_from_binary-base">base</a>, <a href="#image_from_binary-binary">binary</a>, <a href="#image_from_binary-build_settings">build_settings</a>, <a href="#image_from_binary-cmd">cmd</a>, <a href="#image_from_binary-compatible_with">compatible_with</a>, <a href="#image_from_binary-compress">compress</a>,
                  <a href="#image_from_binary-config_fragment">config_fragment</a>, <a href="#image_from_binary-config_media_type">config_media_type</a>, <a href="#image_from_binary-create_parent_directories">create_parent_directories</a>, <a href="#image_from_binary-created">created</a>,
                  <a href="#image_from_binary-created_timestamp">created_timestamp</a>, <a href="#image_from_binary-default_metadata">default_metadata</a>, <a href="#image_from_binary-deprecation">deprecation</a>, <a href="#image_from_binary-entrypoint">entrypoint</a>, <a href="#image_from_binary-env">env</a>, <a href="#image_from_binary-env_file">env_file</a>,
                  <a href="#image_from_binary-estargz">estargz</a>, <a href="#image_from_binary-exec_compatible_with">exec_compatible_with</a>, <a href="#image_from_binary-exec_group_compatible_with">exec_group_compatible_with</a>, <a href="#image_from_binary-exec_properties">exec_properties</a>,
                  <a href="#image_from_binary-extra_default_outputs">extra_default_outputs</a>, <a href="#image_from_binary-features">features</a>, <a href="#image_from_binary-format">format</a>, <a href="#image_from_binary-format_config">format_config</a>, <a href="#image_from_binary-include_runfiles">include_runfiles</a>,
                  <a href="#image_from_binary-infer_working_dir">infer_working_dir</a>, <a href="#image_from_binary-kind">kind</a>, <a href="#image_from_binary-label_files">label_files</a>, <a href="#image_from_binary-labels">labels</a>, <a href="#image_from_binary-layer_annotations">layer_annotations</a>,
                  <a href="#image_from_binary-layer_annotations_file">layer_annotations_file</a>, <a href="#image_from_binary-layer_budget">layer_budget</a>, <a href="#image_from_binary-layer_media_type">layer_media_type</a>, <a href="#image_from_binary-layers">layers</a>, <a href="#image_from_binary-load_specs">load_specs</a>,
                  <a href="#image_from_binary-omit_media_type">omit_media_type</a>, <a href="#image_from_binary-omit_platform">omit_platform</a>, <a href="#image_from_binary-package_metadata">package_metadata</a>, <a href="#image_from_binary-path">path</a>, <a href="#image_from_binary-platforms">platforms</a>, <a href="#image_from_binary-policy">policy</a>,
                  <a href="#image_from_binary-push_specs">push_specs</a>, <a href="#image_from_binary-restricted_to">restricted_to</a>, <a href="#image_from_binary-runfiles_path">runfiles_path</a>, <a href="#image_from_binary-runfiles_shared_path">runfiles_shared_path</a>,
                  <a href="#image_from_binary-runfiles_sharing_mode">runfiles_sharing_mode</a>, <a href="#image_from_binary-soci">soci</a>, <a href="#image_from_binary-soci_min_layer_size">soci_min_layer_size</a>, <a href="#image_from_binary-soci_span_size">soci_span_size</a>, <a href="#image_from_binary-stamp">stamp</a>,
                  <a href="#image_from_binary-stamp_created">stamp_created</a>, <a href="#image_from_binary-stop_signal">stop_signal</a>, <a href="#image_from_binary-subject">subject</a>, <a href="#image_from_binary-tags">tags</a>, <a href="#image_from_binary-target_compatible_with">target_compatible_with</a>, <a href="#image_from_binary-testonly">testonly</a>,
                  <a href="#image_from_binary-toolchains">toolchains</a>, <a href="#image_from_binary-tree_artifact_handling">tree_artifact_handling</a>, <a href="#image_from_binary-use_runfiles_groups">use_runfiles_groups</a>, <a href="#image_from_binary-user">user</a>, <a href="#image_from_binary-visibility">visibility</a>,
                  <a href="#image_from_binary-working_dir">working_dir</a>, <a href="#image_from_binary-zstd_chunked">zstd_chunked</a>)
</pre>

Packages a *_binary target into a container image.

This is a convenience macro that combines layer_from_binary and image_manifest (or image_index)
into a single target. It is the simplest way to containerize any Bazel `*_binary` target
(Go, C++, Python, Java, Rust, etc.).

The binary's `args`, `env`, and runfiles are automatically extracted and applied to the
image configuration:
- **entrypoint** is set to the binary's path inside the image
- **cmd** is populated from the binary's `args` attribute
- **env** is populated from the binary's `env` attribute (or RunEnvironmentInfo provider)
- **working_dir** is set to the binary's runfiles root (unless `infer_working_dir = False`,
  which keeps the base image's working directory)

If the binary's rules describe its runfiles groups (see rules_runfiles_group), the runfiles are
split into separate layers based on the groups. This allows for better caching: stable layers
(interpreter, stdlib) change infrequently and can be shared, while the application code layer
changes with each build. The executable layer comes last. Set `policy` to a
`runfiles_group_policy` target to choose which groups go into each layer.
An explicit policy overrides the binary's policy hint and the workspace default.

All image_manifest attributes (base, env, labels, annotations, etc.) are inherited and
forwarded to the underlying image_manifest. The binary layer is always appended as the
last layer, after any layers specified in the `layers` attribute.

Layer settings such as `compress`, `format`, `estargz`, `zstd_chunked`, `default_metadata`
and the runfiles layout attributes are forwarded to the underlying layer_from_binary.
Layer settings whose name clashes with an image_manifest attribute are prefixed with
`layer_` (`layer_annotations`, `layer_annotations_file`, `layer_media_type`).

Example:

```python
load("@rules_go//go:def.bzl", "go_binary")
load("@rules_img//img:image.bzl", "image_from_binary")

go_binary(
    name = "server",
    srcs = ["main.go"],
    env = {"GIN_MODE": "release"},
)

# Package the Go binary with a distroless base
image_from_binary(
    name = "app_image",
    binary = ":server",
    base = "@distroless_base",
)

# Custom path and additional layers
image_from_binary(
    name = "full_image",
    binary = "//cmd/server",
    base = "@ubuntu",
    path = "/usr/local/bin/",
    layers = [":config_layer"],
    env = {"LOG_LEVEL": "info"},
)

# Multi-platform image
image_from_binary(
    name = "multiarch_image",
    binary = "//cmd/server",
    base = "@distroless_base",
    platforms = [
        "//:linux_amd64",
        "//:linux_arm64",
    ],
)
```

Targets created:
- `<name>.layer`: The layer_from_binary containing the executable and its runfiles
- `<name>` (or `<name>.manifest` + `<name>` for multi-platform): The image manifest/index

### Renaming a dynamically linked executable

An ELF executable can have a RUNPATH such as `$ORIGIN/app.runfiles/_main/_solib_k8/...`.
Changing its image path to `/opt/wrapped` leaves that string in the binary. A
wrapper can also expose a different basename before packaging. The loader may
then fail to find a library even though it is in the image. This applies to
both grouped and single-layer images.

Keep the linked basename when possible. A directory path such as `/opt/`
preserves the input executable's basename. If the entrypoint must be named
`wrapped` and its loader expects `app.runfiles`, set the visible tree explicitly.
The inferred working directory follows `runfiles_path`.

```python
image_from_binary(
    name = "wrapped_image",
    binary = ":app",
    path = "/opt/wrapped",
    runfiles_path = "/opt/app.runfiles",
)
```

If a launcher also searches for `wrapped.runfiles` beside its executable, keep
the default tree and give the loader a second name for it. Choose an unused
path for the link. Its relative target is resolved from the link's directory.

```python
load("@rules_img//img:layer.bzl", "image_layer")

image_layer(
    name = "loader_alias",
    symlinks = {"/opt/app.runfiles": "wrapped.runfiles"},
)

image_from_binary(
    name = "launcher_image",
    binary = ":app",
    layers = [":loader_alias"],
    path = "/opt/wrapped",
)
```

**ATTRIBUTES**


| Name  | Description | Type | Mandatory | Default |
| :------------- | :------------- | :------------- | :------------- | :------------- |
| <a id="image_from_binary-name"></a>name |  A unique name for this macro instance. Normally, this is also the name for the macro's main or only target. The names of any other targets that this macro might create will be this name with a string suffix.   | <a href="https://bazel.build/concepts/labels#target-names">Name</a> | required |  |
| <a id="image_from_binary-annotations"></a>annotations |  This field contains arbitrary metadata for the manifest.<br><br>Subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `None`  |
| <a id="image_from_binary-annotations_file"></a>annotations_file |  File containing annotations for the manifest, as JSON or newline-delimited text.<br><br>The file is parsed in one of the following formats, auto-detected from its contents:<br><br>- JSON object with string values: `{"key": "value"}` - JSON object with list values: `{"key": ["value1", "value2"]}` (the last value wins) - JSON array of `KEY=VALUE` strings: `["key=value"]` - newline-delimited `KEY=VALUE` text (one per line; blank lines and `#` comments are ignored)<br><br>Values in JSON objects are used verbatim, so they can encode arbitrary strings including values that contain `=`, spaces, or newlines. The `KEY=VALUE` forms (JSON array and text) split on the first `=` and trim surrounding whitespace from the key and value.<br><br>Annotations from this file are merged with annotations specified via the `annotations` attribute. Values from the file take precedence over the `annotations` attribute for matching keys.<br><br>Example file content: <pre><code>version=1.0.0&#10;build.date=2024-01-15&#10;source.url=https://github.com/...</code></pre><br><br>Each annotation is subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_from_binary-artifact_type"></a>artifact_type |  Optional IANA media type of the artifact when the manifest is used for an artifact.<br><br>This sets the `artifactType` field in the OCI manifest, as defined in the [OCI Image Spec](https://github.com/opencontainers/image-spec/blob/main/manifest.md#image-manifest-property-descriptions).<br><br>Common values include `application/vnd.cncf.helm.chart.v1` for Helm charts or `application/spdx+json` for SPDX SBOMs.   | String | optional |  `None`  |
| <a id="image_from_binary-aspect_hints"></a>aspect_hints |  <a href="https://bazel.build/reference/be/common-definitions#common.aspect_hints">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="image_from_binary-automatic_referrers"></a>automatic_referrers |  Whether to generate automatic referrers (such as an SBOM) for this image.<br><br>Automatic referrers are only generated when an automatic referrers toolchain is registered (for example `@rules_img_sbom//toolchains:cyclonedx`); without one, this attribute has no effect.<br><br>* **`auto`** (default): generate them for container images. An `image_manifest` that   describes an artifact rather than a container image (it sets `artifact_type`, `subject` or   `config_media_type`, like a Helm chart or an SBOM) gets none. * **`enabled`**: always generate them. * **`disabled`**: never generate them, for example for an ORAS artifact or a Helm chart   built from regular layers.<br><br>See [supply chain security](/docs/supply-chain.md).   | String | optional |  `None`  |
| <a id="image_from_binary-base"></a>base |  Base image to inherit layers from. Should provide ImageManifestInfo or ImageIndexInfo.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_from_binary-binary"></a>binary |  The *_binary target to package into the image.<br><br>The binary's `args` and `env` attributes are extracted and applied as image configuration (cmd and env). The `data` attribute is used for `$(location)` expansion in args and env values.<br><br>If the binary's rules describe its runfiles groups, the runfiles are split into separate layers per group.   | <a href="https://bazel.build/concepts/labels">Label</a> | required |  |
| <a id="image_from_binary-build_settings"></a>build_settings |  Build settings for template expansion.<br><br>Maps template variable names to string_flag targets. These values can be used in env, labels, and annotations attributes using `{{.VARIABLE_NAME}}` syntax (Go template).<br><br>Example: <pre><code class="language-python">build_settings = {&#10;    "REGISTRY": "//settings:docker_registry",&#10;    "VERSION": "//settings:app_version",&#10;}</code></pre><br><br>See [template expansion](/docs/templating.md) for more details.   | Dictionary: String -> Label | optional |  `None`  |
| <a id="image_from_binary-cmd"></a>cmd |  Default arguments to the entrypoint of the container. These values act as defaults and may be replaced by any specified when creating a container. If an Entrypoint value is not specified, then the first entry of the Cmd array SHOULD be interpreted as the executable to run.<br><br>Defaults to `[INHERIT_FROM_BASE]`: the value is inherited from the base image (or, for `image_from_binary`, from the packaged binary's `args`). Set it to an explicit list to override, or to `[]` to unset it. An `INHERIT_FROM_BASE` item inside the list is replaced in place by the base image's cmd, so `[INHERIT_FROM_BASE, "--flag"]` appends `"--flag"` to it.   | List of strings | optional |  `None`  |
| <a id="image_from_binary-compatible_with"></a>compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.compatible_with">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="image_from_binary-compress"></a>compress |  Compression algorithm to use. If set to 'auto', uses the global default compression setting.<br><br>'none' leaves the layer uncompressed, which is the useful choice for an EROFS layer (the blob is then mountable as it is). EROFS layers cannot be gzip-compressed.<br><br>A `cpio` layer (an initramfs) is also left uncompressed by default. It can be compressed with `gzip` or `zstd`, which the kernel unpacks as it is. The `ext4`, `fat32`, `zip` and `iso9660` formats ignore this attribute.   | String | optional |  `"auto"`  |
| <a id="image_from_binary-config_fragment"></a>config_fragment |  Optional JSON file containing a partial OCI image config, which will be used as a base for the final image config.<br><br>For OCI image configuration fields such as exposed ports or volumes, the JSON should use the top-level `config` object:<br><br><pre><code class="language-json">{&#10;  "config": {&#10;    "ExposedPorts": {&#10;      "8080/tcp": {}&#10;    }&#10;  }&#10;}</code></pre><br><br>When config_media_type is set to a non-OCI type (e.g. Helm), this file is used as the entire config blob as-is.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_from_binary-config_media_type"></a>config_media_type |  Override the config blob media type.<br><br>When set to "application/vnd.oci.empty.v1+json", config_fragment is optional. If omitted, an empty JSON config descriptor is produced automatically with the content inlined as data (`"data": "e30="`).<br><br>For other non-OCI types (e.g. "application/vnd.cncf.helm.config.v1+json" for Helm charts), config_fragment is required and used verbatim as the config blob (no OCI image structure).   | String | optional |  `None`  |
| <a id="image_from_binary-create_parent_directories"></a>create_parent_directories |  Whether to automatically create parent directory entries in the tar file for all files. If set to 'auto', uses the global default create_parent_directories setting. When enabled, parent directories will be created automatically for all files in the layer.   | String | optional |  `"auto"`  |
| <a id="image_from_binary-created"></a>created |  Optional file containing a datetime string (RFC 3339 format) for when the image was created.<br><br>This is commonly used with Bazel's stamping mechanism to embed the build timestamp.<br><br>Mutually exclusive with `created_timestamp`. Takes precedence over `stamp_created`.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_from_binary-created_timestamp"></a>created_timestamp |  Optional datetime string (RFC 3339 format) for when the image was created.<br><br>Subject to [template expansion](/docs/templating.md), so the timestamp can come from a stamp value. `{{.BUILD_TIMESTAMP_RFC3339}}` is Bazel's build time, converted from the volatile `BUILD_TIMESTAMP` workspace status value:<br><br><pre><code class="language-python">image_manifest(&#10;    name = "my_app",&#10;    created_timestamp = "{{.BUILD_TIMESTAMP_RFC3339}}",  # same as stamp_created = "enabled"&#10;    layers = [":app_layer"],&#10;)</code></pre><br><br>If the expanded value is empty -- which is what happens when stamping is inactive -- the `created` field is left unset, keeping the image reproducible.<br><br>Mutually exclusive with `created`.   | String | optional |  `None`  |
| <a id="image_from_binary-default_metadata"></a>default_metadata |  JSON-encoded default metadata to apply to all files in the layers. Can include fields like mode, uid, gid, uname, gname, mtime, pax_records, and pax_records_base64. Applies to regular files (including tree contents) and symlinks. Generated directories inherit only mtime, retaining their default mode and ownership. Symlinks skip its `SCHILY.xattr.user.*` PAX records, because Linux only allows `user.*` xattrs on regular files and directories; per-file metadata is applied as written.<br><br>Accepts the same value as image_layer's attribute of the same name, so img/layer.bzl's file_metadata() builds it.   | String | optional |  `""`  |
| <a id="image_from_binary-deprecation"></a>deprecation |  <a href="https://bazel.build/reference/be/common-definitions#common.deprecation">Inherited rule attribute</a>   | String; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="image_from_binary-entrypoint"></a>entrypoint |  A list of arguments to use as the command to execute when the container starts. These values act as defaults and may be replaced by an entrypoint specified when creating a container.<br><br>Defaults to `[INHERIT_FROM_BASE]`: the entrypoint is inherited from the base image (or, for `image_from_binary`, from the packaged binary). Set it to an explicit list to override, or to `[]` to unset it. An `INHERIT_FROM_BASE` item inside the list is replaced in place by the base image's entrypoint, so `[INHERIT_FROM_BASE, "--flag"]` appends `"--flag"` to it.   | List of strings | optional |  `None`  |
| <a id="image_from_binary-env"></a>env |  Default environment variables to set when starting a container based on this image.<br><br>Subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `None`  |
| <a id="image_from_binary-env_file"></a>env_file |  File containing environment variables to set when starting a container based on this image.<br><br>The file may be JSON or newline-delimited text, auto-detected from its contents:<br><br>- JSON object with string values: `{"KEY": "value"}` - JSON object with list values: `{"KEY": ["value1", "value2"]}` (the last value wins) - JSON array of `KEY=VALUE` strings: `["KEY=value"]` - newline-delimited `KEY=VALUE` text (one per line; blank lines and `#` comments are ignored)<br><br>Values in JSON objects are used verbatim and may contain `=`, spaces, or newlines. The `KEY=VALUE` forms split on the first `=` and trim surrounding whitespace.<br><br>Values from the `env` attribute (or expanded templates) take precedence over the file.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_from_binary-estargz"></a>estargz |  Whether to use estargz format. If set to 'auto', uses the global default estargz setting. When enabled, the layer will be optimized for lazy pulling and will be compatible with the estargz format.   | String | optional |  `"auto"`  |
| <a id="image_from_binary-exec_compatible_with"></a>exec_compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.exec_compatible_with">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="image_from_binary-exec_group_compatible_with"></a>exec_group_compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.exec_group_compatible_with">Inherited rule attribute</a>   | Dictionary: String -> List of labels; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="image_from_binary-exec_properties"></a>exec_properties |  <a href="https://bazel.build/reference/be/common-definitions#common.exec_properties">Inherited rule attribute</a>   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `None`  |
| <a id="image_from_binary-extra_default_outputs"></a>extra_default_outputs |  How to handle an executable's additional default outputs (the rest of `DefaultInfo.files` beyond the executable itself).<br><br>Those files are placed at the same offset relative to the executable that they have in the source tree, so a file that lives above the executable's directory needs a path in the image that is deep enough to place it. This setting decides what happens when it isn't:<br><br>- `"best_effort"` (default): place every additional default output that fits, and silently   drop the ones that would land above the image root. This is what wrapper rules such as   bazel-lib's `transition_binary` need, where the executable is a symlink in a sibling   directory of the real outputs. - `"drop"`: never place additional default outputs. Only the executable itself (and its   runfiles, if `include_runfiles` is True) is included. - `"strict"`: place every additional default output, and fail the build if any of them   would land above the image root.   | String | optional |  `"best_effort"`  |
| <a id="image_from_binary-features"></a>features |  <a href="https://bazel.build/reference/be/common-definitions#common.features">Inherited rule attribute</a>   | List of strings | optional |  `None`  |
| <a id="image_from_binary-format"></a>format |  Container format of the layer blob, orthogonal to `compress`.<br><br>'tar' writes an OCI tar changeset. 'erofs' writes a mountable EROFS filesystem image. 'ext4' and 'fat32' write an ext4 or FAT32 filesystem image, 'iso9660' an ISO 9660 image (with the Rock Ridge, Joliet and UDF extensions and El Torito boot entries as options), 'cpio' a cpio archive in the newc format (an initramfs), and 'zip' a standalone ZIP archive. If set to 'auto', uses the global default --@rules_img//img/settings:layer_format setting.<br><br>An EROFS layer is a filesystem, not a changeset. See docs/erofs-layers.md before using it.<br><br>See docs/filesystems.md for how the formats compare.   | String | optional |  `"auto"`  |
| <a id="image_from_binary-format_config"></a>format_config |  Options of the filesystem image the layer is written as: an `ext4_config` target for `format = "ext4"`, a `fat32_config` target for `format = "fat32"`, an `iso9660_config` target for `format = "iso9660"`, a `zip_config` target for `format = "zip"`, a `cpio_config` target for `format = "cpio"`, or an `erofs_config` target for `format = "erofs"`.<br><br>Without it, every option of the format is left at its default. A config for a format other than the layer's own is a configuration error, since it would silently have no effect.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_from_binary-include_runfiles"></a>include_runfiles |  Whether to include runfiles for the binary target. When True (default), the binary's runfiles tree is included and the working directory is set to the runfiles root. Set to False for statically linked binaries that don't need runfiles.   | Boolean | optional |  `True`  |
| <a id="image_from_binary-infer_working_dir"></a>infer_working_dir |  Whether to infer the image's working directory from the binary's runfiles tree.<br><br>When True (default) and `include_runfiles` is True, the working directory is set to the main workspace directory inside the runfiles tree, which is where a binary launched through the runfiles convention expects to run.<br><br>When False, the binary layer contributes no working directory, so the base image's working directory is kept unless the `working_dir` attribute is set explicitly.   | Boolean | optional |  `True`  |
| <a id="image_from_binary-kind"></a>kind |  The kind of image to produce.<br><br>* "auto": Creates a single-platform manifest if zero or one platforms are provided, otherwise creates an index. * "manifest": Always creates a single-platform manifest. Fails if multiple platforms are provided. * "index": Always creates a multi-platform index.   | String; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `"auto"`  |
| <a id="image_from_binary-label_files"></a>label_files |  Files containing labels for the image config, as JSON or newline-delimited text.<br><br>Each file is parsed in one of the following formats, auto-detected from its contents:<br><br>- JSON object with string values: `{"key": "value"}` - JSON object with list values: `{"key": ["value1", "value2"]}` (the last value wins) - JSON array of `KEY=VALUE` strings: `["key=value"]` - newline-delimited `KEY=VALUE` text (one per line; blank lines and `#` comments are ignored)<br><br>Values in JSON objects are used verbatim, so they can encode arbitrary strings including values that contain `=`, spaces, or newlines. The `KEY=VALUE` forms (JSON array and text) split on the first `=` and trim surrounding whitespace from the key and value.<br><br>Labels from these files are merged together, and then merged with labels specified via the `labels` attribute. Values from files take precedence over the `labels` attribute for matching keys.<br><br>Example file content: <pre><code>org.opencontainers.image.version=1.0.0&#10;org.opencontainers.image.authors=team@example.com</code></pre><br><br>Each label value is subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="image_from_binary-labels"></a>labels |  This field contains arbitrary metadata for the container.<br><br>Subject to [template expansion](/docs/templating.md).   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `None`  |
| <a id="image_from_binary-layer_annotations"></a>layer_annotations |  Annotations to add to the binary layer's descriptor, as key-value pairs. Forwarded to the `annotations` attribute of the `<name>.layer` target. The `annotations` attribute of this macro sets manifest annotations instead.   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `{}`  |
| <a id="image_from_binary-layer_annotations_file"></a>layer_annotations_file |  File containing annotations for the binary layer's descriptor. Forwarded to the `annotations_file` attribute of the `<name>.layer` target; see layer_from_binary for the accepted formats. The `annotations_file` attribute of this macro sets manifest annotations instead.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_from_binary-layer_budget"></a>layer_budget |  Soft target for the total number of binary and runfiles layers. If set to a value > 0 and the binary is split into runfiles groups, groups are merged down to this limit using the merge algorithm from rules_runfiles_group. The algorithm respects group rank (only merges within the same rank), do_not_merge flags, merge affinity (groups sharing an affinity are preferred merge partners), and weight hints (lighter groups merge first). This is a target, not a hard cap: protected policy outputs, do_not_merge groups, and rank boundaries can prevent further merging, including at a budget of one. 0 means no limit (all groups become separate layers).   | Integer | optional |  `0`  |
| <a id="image_from_binary-layer_media_type"></a>layer_media_type |  Override the media type of the binary layer(s). By default, the media type is derived from the layer format and compression. Forwarded to the `media_type` attribute of the `<name>.layer` target.   | String | optional |  `""`  |
| <a id="image_from_binary-layers"></a>layers |  Additional layers to include in the image. The binary layer is automatically appended to the end of this list.   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `[]`  |
| <a id="image_from_binary-load_specs"></a>load_specs |  Load configurations to produce DeployInfo for this image.<br><br>Each entry should be an `image_load_spec` target (providing `LoadConfigInfo`). When set (together with or without `push_specs`), this rule additionally returns `DeployInfo`, making it directly usable as an operation in `multi_deploy`.<br><br>Example: <pre><code class="language-python">image_load_spec(&#10;    name = "load_config",&#10;    tag = "my-app:latest",&#10;)&#10;&#10;image_manifest(&#10;    name = "my_app",&#10;    base = "@distroless_cc",&#10;    layers = [":app_layer"],&#10;    load_specs = [":load_config"],&#10;)&#10;&#10;multi_deploy(&#10;    name = "deploy",&#10;    operations = [":my_app"],&#10;)</code></pre>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="image_from_binary-omit_media_type"></a>omit_media_type |  Leave the top-level `mediaType` field out of the manifest.<br><br>The OCI image spec says a manifest SHOULD set `mediaType`, so keep the default unless the manifest has to be byte-identical to one written by a tool that omits the field. `helm push` is one: a Helm chart manifest whose config, layers and annotations match Helm's gets the digest Helm pushes only when this attribute is set.<br><br>Only the manifest bytes change. The manifest's descriptor, its entries in an `image_index` or OCI layout, and the `Content-Type` sent to a registry keep `application/vnd.oci.image.manifest.v1+json`.<br><br>Example: <pre><code class="language-python">image_manifest(&#10;    name = "chart",&#10;    config_fragment = ":chart_config.json",&#10;    config_media_type = "application/vnd.cncf.helm.config.v1+json",&#10;    layers = [":chart_layer"],&#10;    omit_media_type = True,&#10;)</code></pre>   | Boolean | optional |  `None`  |
| <a id="image_from_binary-omit_platform"></a>omit_platform |  Leave the platform out of this manifest's descriptor.<br><br>By default, the descriptor advertises the platform the manifest was built for, which is what lets an `image_index` pick the right manifest per platform.<br><br>Set this for a manifest that describes an artifact rather than a container image -- an ORAS artifact, a Helm chart, an SBOM. Such a manifest has no platform of its own, so the descriptor would fall back to whatever platform the build happened to target (the host platform, unless `platform` is set). In an index, that is both misleading -- a runtime may resolve the index to the artifact instead of the image -- and non-reproducible, since the index digest then depends on the machine that ran the build.<br><br>Only the descriptor is affected: the image config still records its os and architecture.<br><br>Example: <pre><code class="language-python">image_manifest(&#10;    name = "sbom",&#10;    artifact_type = "application/spdx+json",&#10;    config_media_type = "application/vnd.oci.empty.v1+json",&#10;    layers = [":sbom_layer"],&#10;    omit_platform = True,&#10;)</code></pre>   | Boolean | optional |  `None`  |
| <a id="image_from_binary-package_metadata"></a>package_metadata |  <a href="https://bazel.build/reference/be/common-definitions#common.package_metadata">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="image_from_binary-path"></a>path |  Optional path of the binary inside the image. If the path ends with a slash ("/"), the basename of the binary will be automatically appended. If unset, this defaults to the rlocationpath of the binary (e.g., "_main/cmd/server/server_/server").   | String | optional |  `""`  |
| <a id="image_from_binary-platforms"></a>platforms |  Target platforms to build the image for. If empty, the image is built for the current target platform. If more than one platform is provided, an image_index is automatically created.   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `[]`  |
| <a id="image_from_binary-policy"></a>policy |  Grouping policy. Defaults to the binary hint, then the workspace default_policy flag.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_from_binary-push_specs"></a>push_specs |  Push configurations to produce DeployInfo for this image.<br><br>Each entry should be an `image_push_spec` target (providing `PushConfigInfo`). When set (together with or without `load_specs`), this rule additionally returns `DeployInfo`, making it directly usable as an operation in `multi_deploy`.<br><br>Example: <pre><code class="language-python">image_push_spec(&#10;    name = "push_config",&#10;    registry = "gcr.io",&#10;    repository = "my-project/my-app",&#10;    tag = "latest",&#10;)&#10;&#10;image_manifest(&#10;    name = "my_app",&#10;    base = "@distroless_cc",&#10;    layers = [":app_layer"],&#10;    push_specs = [":push_config"],&#10;)&#10;&#10;multi_deploy(&#10;    name = "deploy",&#10;    operations = [":my_app"],&#10;)</code></pre>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="image_from_binary-restricted_to"></a>restricted_to |  <a href="https://bazel.build/reference/be/common-definitions#common.restricted_to">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="image_from_binary-runfiles_path"></a>runfiles_path |  Optional path of the runfiles directory of the binary inside the image. If unset, this defaults to the path of the binary with a .runfiles suffix (e.g., "_main/cmd/server/server_/server.runfiles"). Set `runfiles_path` to preserve a directory name embedded in an executable when renaming it.   | String | optional |  `""`  |
| <a id="image_from_binary-runfiles_shared_path"></a>runfiles_shared_path |  Optional path of the shared runfiles directory inside the image. This is only used when runfiles sharing is enabled and has a global default.   | String | optional |  `""`  |
| <a id="image_from_binary-runfiles_sharing_mode"></a>runfiles_sharing_mode |  How to process runfiles. Runfiles can either be placed next to the executable (in a directory with a .runfiles suffix, the runfiles_path attribute), or placed in a shared runfiles path. In shared mode, top-level entries under `runfiles_path` link into `runfiles_shared_path` unless the paths coincide.<br><br>Possible settings:<br><br>* `"auto"`: Share runfiles based on the global default and based on the presence of `RunfilesGroupInfo`.     Globally, runfiles sharing can be set to `"shared"`, `"private"`, or `"auto"`, where auto shares runfiles if `RunfilesGroupInfo` is provided. * `"shared"`: Always share runfiles. * `"private"`: Never share runfiles   | String | optional |  `"auto"`  |
| <a id="image_from_binary-soci"></a>soci |  Whether to build a SOCI Index Manifest v2 for this image.<br><br>- **`auto`** (default): defers to the global `--@rules_img//img/settings:soci` setting. - **`enabled`**: build a SOCI index. Each gzip layer's ztoc is reused from the layer   (when the layer emitted one) or generated on the fly; the image manifest gains a   `com.amazon.soci.index-digest` annotation (which changes its digest). For lazy   pulling with soci-snapshotter to work end-to-end, wrap the image in an `image_index`   (which emits the OCI-index cross-reference entry). See [SOCI](/docs/soci.md). - **`disabled`**: never build a SOCI index.   | String | optional |  `None`  |
| <a id="image_from_binary-soci_min_layer_size"></a>soci_min_layer_size |  Layers smaller than this many bytes are omitted from the SOCI index. -1 (default) uses the global //img/settings:soci_min_layer_size.   | Integer | optional |  `None`  |
| <a id="image_from_binary-soci_span_size"></a>soci_span_size |  Span size (uncompressed bytes between ztoc checkpoints). -1 (default) uses the global //img/settings:soci_span_size.   | Integer | optional |  `None`  |
| <a id="image_from_binary-stamp"></a>stamp |  Controls build stamping for template expansion.<br><br>- **`auto`** (default): Defers to the global `--@rules_img//img/settings:stamp` setting. - **`force`**: Always stamp if templates contain `{{}}` placeholders, ignoring Bazel's `--stamp` flag. - **`disabled`**: Never include stamp information.<br><br>See [template expansion](/docs/templating.md) for available stamp variables.   | String | optional |  `None`  |
| <a id="image_from_binary-stamp_created"></a>stamp_created |  Whether to stamp the image config's `created` timestamp with Bazel's build time.<br><br>Shorthand for `created_timestamp = "{{.BUILD_TIMESTAMP_RFC3339}}"`.<br><br>- **`auto`** (default): defers to the global `--@rules_img//img/settings:stamp_created`   setting, which itself defaults to `disabled`. - **`enabled`**: set the config's `created` field to the build time. Since `BUILD_TIMESTAMP`   is a volatile workspace status value, this is best-effort: it makes the image   non-reproducible, and the timestamp only refreshes when the image is rebuilt for   other reasons (see [templating](/docs/templating.md)). Requires stamping to be   active (Bazel's `--stamp`, or `stamp = "force"`); without it the field stays unset. - **`disabled`**: never stamp the `created` field.<br><br>Ignored when `created` or `created_timestamp` is set.   | String | optional |  `None`  |
| <a id="image_from_binary-stop_signal"></a>stop_signal |  This field contains the system call signal that will be sent to the container to exit. The signal can be a signal name in the format SIGNAME, for instance SIGKILL or SIGRTMIN+3.<br><br>Defaults to `INHERIT_FROM_BASE`: the value is inherited from the base image. Set it to an explicit value to override, or to `""` to unset it (do not inherit from the base).   | String | optional |  `None`  |
| <a id="image_from_binary-subject"></a>subject |  Optional subject for the manifest.<br><br>Sets the `subject` field in the OCI manifest, which is a descriptor pointing to another manifest or index. This is used for establishing referrer relationships, such as attaching SBOMs, signatures, or attestations to an existing image.<br><br>The target must provide either ImageManifestInfo or ImageIndexInfo.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_from_binary-tags"></a>tags |  <a href="https://bazel.build/reference/be/common-definitions#common.tags">Inherited rule attribute</a>   | List of strings; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="image_from_binary-target_compatible_with"></a>target_compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.target_compatible_with">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="image_from_binary-testonly"></a>testonly |  <a href="https://bazel.build/reference/be/common-definitions#common.testonly">Inherited rule attribute</a>   | Boolean; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="image_from_binary-toolchains"></a>toolchains |  <a href="https://bazel.build/reference/be/common-definitions#common.toolchains">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="image_from_binary-tree_artifact_handling"></a>tree_artifact_handling |  How to handle duplicate tree artifacts (directories) in the layer. If set to 'full', each tree artifact is stored at its intended path (no deduplication). If set to 'deduplicate_symlink', duplicate tree artifacts are replaced with symlinks to the first occurrence. If set to 'auto', uses the global default from --@rules_img//img/settings:layer_tree_artifact_handling. When file metadata is configured, trees are stored in full so path-specific metadata is preserved. Regular files with identical contents and metadata still deduplicate.   | String | optional |  `"auto"`  |
| <a id="image_from_binary-use_runfiles_groups"></a>use_runfiles_groups |  Whether to split the binary's runfiles into one layer per runfiles group. Off by default. See layer_from_binary's attribute of the same name.   | Boolean; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `False`  |
| <a id="image_from_binary-user"></a>user |  The username or UID which is a platform-specific structure that allows specific control over which user the process run as. This acts as a default value to use when the value is not specified when creating a container.<br><br>Defaults to `INHERIT_FROM_BASE`: the value is inherited from the base image. Set it to an explicit value to override, or to `""` to unset it (do not inherit from the base).   | String | optional |  `None`  |
| <a id="image_from_binary-visibility"></a>visibility |  The visibility to be passed to this macro's exported targets. It always implicitly includes the location where this macro is instantiated, so this attribute only needs to be explicitly set if you want the macro's targets to be additionally visible somewhere else.   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  |
| <a id="image_from_binary-working_dir"></a>working_dir |  Sets the current working directory of the entrypoint process in the container. This value acts as a default and may be replaced by a working directory specified when creating a container.<br><br>Defaults to `INHERIT_FROM_BASE`: the value is inherited from the base image (or, for `image_from_binary`, from the packaged binary). Set it to an explicit value to override, or to `""` to unset it (do not inherit from the base).   | String | optional |  `None`  |
| <a id="image_from_binary-zstd_chunked"></a>zstd_chunked |  Whether to use the zstd:chunked format. If set to 'auto', uses the global default zstd_chunked setting. When enabled, the layer is written with content-defined chunks and a table of contents, so compatible runtimes (podman, CRI-O) can fetch and deduplicate individual chunks. Requires zstd compression and cannot be combined with estargz.   | String | optional |  `"auto"`  |


