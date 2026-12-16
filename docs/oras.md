<!-- Generated with Stardoc: http://skydoc.bazel.build -->

Public API for container oras rules.

<a id="oras_file_layer"></a>

## oras_file_layer

<pre>
load("@rules_img//img:oras.bzl", "oras_file_layer")

oras_file_layer(*, <a href="#oras_file_layer-name">name</a>, <a href="#oras_file_layer-src">src</a>, <a href="#oras_file_layer-annotations">annotations</a>, <a href="#oras_file_layer-aspect_hints">aspect_hints</a>, <a href="#oras_file_layer-compatible_with">compatible_with</a>, <a href="#oras_file_layer-deprecation">deprecation</a>,
                <a href="#oras_file_layer-exec_compatible_with">exec_compatible_with</a>, <a href="#oras_file_layer-exec_group_compatible_with">exec_group_compatible_with</a>, <a href="#oras_file_layer-exec_properties">exec_properties</a>, <a href="#oras_file_layer-features">features</a>, <a href="#oras_file_layer-kind">kind</a>,
                <a href="#oras_file_layer-media_type">media_type</a>, <a href="#oras_file_layer-package_metadata">package_metadata</a>, <a href="#oras_file_layer-restricted_to">restricted_to</a>, <a href="#oras_file_layer-tags">tags</a>, <a href="#oras_file_layer-target_compatible_with">target_compatible_with</a>, <a href="#oras_file_layer-testonly">testonly</a>,
                <a href="#oras_file_layer-title">title</a>, <a href="#oras_file_layer-toolchains">toolchains</a>, <a href="#oras_file_layer-visibility">visibility</a>)
</pre>

Creates an ORAS-compatible layer from a single file.

This macro wraps `layer_from_file` and adds standard ORAS annotations so the
resulting layer can be pushed to and pulled from OCI registries using ORAS
tooling. The `org.opencontainers.image.title` annotation is automatically
set to the base name of the source file (or overridden via the `title` attr).

Two modes are supported via the `kind` attribute:

- `"file"` (default): The source file is used as an opaque blob.
- `"directory"`: The source file is treated as a tar archive. ORAS clients
  will unpack it on pull. The `io.deis.oras.content.unpack` and
  `io.deis.oras.content.digest` annotations are set automatically.

Example:

```python
load("@rules_img//img:oras.bzl", "oras_file_layer")

# Push a single file as an ORAS artifact
oras_file_layer(
    name = "readme_layer",
    src = "README.md",
    media_type = "text/plain",
)

# Push a tar archive that ORAS clients will unpack
oras_file_layer(
    name = "docs_layer",
    src = ":docs.tar.gz",
    kind = "directory",
)
```

**ATTRIBUTES**


| Name  | Description | Type | Mandatory | Default |
| :------------- | :------------- | :------------- | :------------- | :------------- |
| <a id="oras_file_layer-name"></a>name |  A unique name for this macro instance. Normally, this is also the name for the macro's main or only target. The names of any other targets that this macro might create will be this name with a string suffix.   | <a href="https://bazel.build/concepts/labels#target-names">Name</a> | required |  |
| <a id="oras_file_layer-src"></a>src |  The file to use as a layer blob.   | <a href="https://bazel.build/concepts/labels">Label</a> | required |  |
| <a id="oras_file_layer-annotations"></a>annotations |  Annotations to add to the layer metadata as key-value pairs.   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `{}`  |
| <a id="oras_file_layer-aspect_hints"></a>aspect_hints |  <a href="https://bazel.build/reference/be/common-definitions#common.aspect_hints">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="oras_file_layer-compatible_with"></a>compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.compatible_with">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_file_layer-deprecation"></a>deprecation |  <a href="https://bazel.build/reference/be/common-definitions#common.deprecation">Inherited rule attribute</a>   | String; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_file_layer-exec_compatible_with"></a>exec_compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.exec_compatible_with">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_file_layer-exec_group_compatible_with"></a>exec_group_compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.exec_group_compatible_with">Inherited rule attribute</a>   | Dictionary: String -> List of labels; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_file_layer-exec_properties"></a>exec_properties |  <a href="https://bazel.build/reference/be/common-definitions#common.exec_properties">Inherited rule attribute</a>   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `None`  |
| <a id="oras_file_layer-features"></a>features |  <a href="https://bazel.build/reference/be/common-definitions#common.features">Inherited rule attribute</a>   | List of strings | optional |  `None`  |
| <a id="oras_file_layer-kind"></a>kind |  The kind of layer. "file" interprets the layer as-is, "directory" interprets the layer blob as a tar file containing a tree.   | String; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `"file"`  |
| <a id="oras_file_layer-media_type"></a>media_type |  Layer media type. Defaults to "application/vnd.oci.image.layer.v1.tar" if not set.   | String | optional |  `None`  |
| <a id="oras_file_layer-package_metadata"></a>package_metadata |  <a href="https://bazel.build/reference/be/common-definitions#common.package_metadata">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_file_layer-restricted_to"></a>restricted_to |  <a href="https://bazel.build/reference/be/common-definitions#common.restricted_to">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_file_layer-tags"></a>tags |  <a href="https://bazel.build/reference/be/common-definitions#common.tags">Inherited rule attribute</a>   | List of strings; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_file_layer-target_compatible_with"></a>target_compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.target_compatible_with">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="oras_file_layer-testonly"></a>testonly |  <a href="https://bazel.build/reference/be/common-definitions#common.testonly">Inherited rule attribute</a>   | Boolean; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_file_layer-title"></a>title |  Optional override for org.opencontainers.image.title. If left empty, the title is derived from the base name of the blob.   | String; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `""`  |
| <a id="oras_file_layer-toolchains"></a>toolchains |  <a href="https://bazel.build/reference/be/common-definitions#common.toolchains">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="oras_file_layer-visibility"></a>visibility |  The visibility to be passed to this macro's exported targets. It always implicitly includes the location where this macro is instantiated, so this attribute only needs to be explicitly set if you want the macro's targets to be additionally visible somewhere else.   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  |


<a id="oras_layer"></a>

## oras_layer

<pre>
load("@rules_img//img:oras.bzl", "oras_layer")

oras_layer(*, <a href="#oras_layer-name">name</a>, <a href="#oras_layer-srcs">srcs</a>, <a href="#oras_layer-annotations">annotations</a>, <a href="#oras_layer-annotations_file">annotations_file</a>, <a href="#oras_layer-aspect_hints">aspect_hints</a>, <a href="#oras_layer-compatible_with">compatible_with</a>, <a href="#oras_layer-compress">compress</a>,
           <a href="#oras_layer-create_parent_directories">create_parent_directories</a>, <a href="#oras_layer-default_metadata">default_metadata</a>, <a href="#oras_layer-deprecation">deprecation</a>, <a href="#oras_layer-empty_dirs">empty_dirs</a>, <a href="#oras_layer-estargz">estargz</a>,
           <a href="#oras_layer-exec_compatible_with">exec_compatible_with</a>, <a href="#oras_layer-exec_group_compatible_with">exec_group_compatible_with</a>, <a href="#oras_layer-exec_properties">exec_properties</a>, <a href="#oras_layer-extra_default_outputs">extra_default_outputs</a>,
           <a href="#oras_layer-features">features</a>, <a href="#oras_layer-file_metadata">file_metadata</a>, <a href="#oras_layer-format">format</a>, <a href="#oras_layer-format_config">format_config</a>, <a href="#oras_layer-history">history</a>, <a href="#oras_layer-include_runfiles">include_runfiles</a>, <a href="#oras_layer-media_type">media_type</a>,
           <a href="#oras_layer-multi_file_layout">multi_file_layout</a>, <a href="#oras_layer-package_metadata">package_metadata</a>, <a href="#oras_layer-restricted_to">restricted_to</a>, <a href="#oras_layer-root_srcs">root_srcs</a>, <a href="#oras_layer-soci">soci</a>, <a href="#oras_layer-symlinks">symlinks</a>, <a href="#oras_layer-tags">tags</a>,
           <a href="#oras_layer-target_compatible_with">target_compatible_with</a>, <a href="#oras_layer-testonly">testonly</a>, <a href="#oras_layer-title">title</a>, <a href="#oras_layer-toolchains">toolchains</a>, <a href="#oras_layer-tree_artifact_handling">tree_artifact_handling</a>, <a href="#oras_layer-visibility">visibility</a>,
           <a href="#oras_layer-zstd_chunked">zstd_chunked</a>)
</pre>

Creates an ORAS-compatible layer from files and directories.

This macro wraps `image_layer` and adds standard ORAS annotations so the
resulting layer can be pushed to and pulled from OCI registries using ORAS
tooling:

- `org.opencontainers.image.title` is set to the `title` attribute (defaults
  to the target name).
- `io.deis.oras.content.unpack` is set to `"true"` so ORAS clients unpack the
  layer on pull.
- `io.deis.oras.content.digest` is automatically derived from the layer's diff
  ID after the tar is produced.

Example:

```python
load("@rules_img//img:oras.bzl", "oras_layer")

# Package application files as an ORAS artifact
oras_layer(
    name = "app_layer",
    srcs = {
        "/app/bin/server": "//cmd/server",
        "/app/config.json": ":config",
    },
)
```

**ATTRIBUTES**


| Name  | Description | Type | Mandatory | Default |
| :------------- | :------------- | :------------- | :------------- | :------------- |
| <a id="oras_layer-name"></a>name |  A unique name for this macro instance. Normally, this is also the name for the macro's main or only target. The names of any other targets that this macro might create will be this name with a string suffix.   | <a href="https://bazel.build/concepts/labels#target-names">Name</a> | required |  |
| <a id="oras_layer-srcs"></a>srcs |  Files to include in the layer. Keys are paths in the image (e.g., "/app/bin/server"), values are labels to files, executables, or rules_pkg mappings.<br><br>For a rules_pkg mapping, the key is always a directory prefix, even for a single file. The mapping supplies the paths below it, ignoring multi_file_layout and include_runfiles. For example, a mapping for /bin/tool under "/opt/app" installs /opt/app/bin/tool.<br><br>When a value is an executable, the executable is placed at the path key and its runfiles tree is included (unless include_runfiles is set to False). Any additional default outputs of the target (the rest of `DefaultInfo.files` beyond the executable) are also copied, each placed at the same location relative to the executable that it has in the source tree. Outputs that live above the executable need a path key deep enough to hold them; `extra_default_outputs` decides what happens to the ones that don't fit (by default they are dropped).<br><br>When a value is a non-executable target that produces more than one default output, the path key is treated as a directory and the outputs are placed inside it according to `multi_file_layout`. A path key that ends with "/" is always treated as a directory, even when the target produces exactly one output.   | Dictionary: String -> Label | optional |  `None`  |
| <a id="oras_layer-annotations"></a>annotations |  Annotations to add to the layer metadata as key-value pairs.   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `{}`  |
| <a id="oras_layer-annotations_file"></a>annotations_file |  File containing annotations for the layer, as JSON or newline-delimited text.<br><br>The file is parsed in one of the following formats, auto-detected from its contents:<br><br>- JSON object with string values: `{"key": "value"}` - JSON object with list values: `{"key": ["value1", "value2"]}` (the last value wins) - JSON array of `KEY=VALUE` strings: `["key=value"]` - newline-delimited `KEY=VALUE` text (one per line; blank lines and `#` comments are ignored)<br><br>Values in JSON objects are used verbatim, so they can encode arbitrary strings including values that contain `=`, spaces, or newlines. The `KEY=VALUE` forms (JSON array and text) split on the first `=` and trim surrounding whitespace from the key and value.<br><br>Annotations from this file are merged with annotations specified via the `annotations` attribute, which take precedence for matching keys.<br><br>Example file content: <pre><code>version=1.0.0&#10;build.date=2024-01-15&#10;source.url=https://github.com/...</code></pre>   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="oras_layer-aspect_hints"></a>aspect_hints |  <a href="https://bazel.build/reference/be/common-definitions#common.aspect_hints">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="oras_layer-compatible_with"></a>compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.compatible_with">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_layer-compress"></a>compress |  Compression algorithm to use. If set to 'auto', uses the global default compression setting.   | String | optional |  `"gzip"`  |
| <a id="oras_layer-create_parent_directories"></a>create_parent_directories |  Whether to automatically create parent directory entries in the tar file for all files. If set to 'auto', uses the global default create_parent_directories setting. When enabled, parent directories will be created automatically for all files in the layer.   | String | optional |  `"enabled"`  |
| <a id="oras_layer-default_metadata"></a>default_metadata |  JSON-encoded default metadata to apply to all files in the layer. Can include fields like mode, uid, gid, uname, gname, mtime, pax_records, and pax_records_base64. Applies to regular files (including tree contents) and symlinks. Generated directories inherit only mtime; use file_metadata for directory modes or ownership. Symlinks skip its `SCHILY.xattr.user.*` PAX records, because Linux only allows `user.*` xattrs on regular files and directories; per-file metadata is applied as written.   | String | optional |  `None`  |
| <a id="oras_layer-deprecation"></a>deprecation |  <a href="https://bazel.build/reference/be/common-definitions#common.deprecation">Inherited rule attribute</a>   | String; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_layer-empty_dirs"></a>empty_dirs |  Directories to create in the image without a source file. Each directory defaults to mode `0755`, UID 0, and GID 0. Use `file_metadata` to override these values by path.   | List of strings | optional |  `None`  |
| <a id="oras_layer-estargz"></a>estargz |  Whether to use estargz format. If set to 'auto', uses the global default estargz setting. When enabled, the layer will be optimized for lazy pulling and will be compatible with the estargz format.   | String | optional |  `None`  |
| <a id="oras_layer-exec_compatible_with"></a>exec_compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.exec_compatible_with">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_layer-exec_group_compatible_with"></a>exec_group_compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.exec_group_compatible_with">Inherited rule attribute</a>   | Dictionary: String -> List of labels; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_layer-exec_properties"></a>exec_properties |  <a href="https://bazel.build/reference/be/common-definitions#common.exec_properties">Inherited rule attribute</a>   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `None`  |
| <a id="oras_layer-extra_default_outputs"></a>extra_default_outputs |  How to handle an executable's additional default outputs (the rest of `DefaultInfo.files` beyond the executable itself).<br><br>Those files are placed at the same offset relative to the executable that they have in the source tree, so a file that lives above the executable's directory needs a path in the image that is deep enough to place it. This setting decides what happens when it isn't:<br><br>- `"best_effort"` (default): place every additional default output that fits, and silently   drop the ones that would land above the image root. This is what wrapper rules such as   bazel-lib's `transition_binary` need, where the executable is a symlink in a sibling   directory of the real outputs. - `"drop"`: never place additional default outputs. Only the executable itself (and its   runfiles, if `include_runfiles` is True) is included. - `"strict"`: place every additional default output, and fail the build if any of them   would land above the image root.   | String | optional |  `None`  |
| <a id="oras_layer-features"></a>features |  <a href="https://bazel.build/reference/be/common-definitions#common.features">Inherited rule attribute</a>   | List of strings | optional |  `None`  |
| <a id="oras_layer-file_metadata"></a>file_metadata |  Per-file metadata overrides as a dict mapping file paths to JSON-encoded metadata. The path should match the path in the image, including paths inside directory inputs. Directory paths should omit the trailing slash. Metadata specified here overrides any defaults from default_metadata.   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `None`  |
| <a id="oras_layer-format"></a>format |  Container format of the layer blob, orthogonal to `compress`.<br><br>'tar' writes an OCI tar changeset. 'erofs' writes a mountable EROFS filesystem image. 'ext4' and 'fat32' write an ext4 or FAT32 filesystem image, 'iso9660' an ISO 9660 image (with the Rock Ridge, Joliet and UDF extensions and El Torito boot entries as options), 'cpio' a cpio archive in the newc format (an initramfs), and 'zip' a standalone ZIP archive. If set to 'auto', uses the global default --@rules_img//img/settings:layer_format setting.<br><br>An EROFS layer is a filesystem, not a changeset. See docs/erofs-layers.md before using it.<br><br>See docs/filesystems.md for how the formats compare.   | String | optional |  `None`  |
| <a id="oras_layer-format_config"></a>format_config |  Options of the filesystem image the layer is written as: an `ext4_config` target for `format = "ext4"`, a `fat32_config` target for `format = "fat32"`, an `iso9660_config` target for `format = "iso9660"`, a `zip_config` target for `format = "zip"`, a `cpio_config` target for `format = "cpio"`, or an `erofs_config` target for `format = "erofs"`.<br><br>Without it, every option of the format is left at its default. A config for a format other than the layer's own is a configuration error, since it would silently have no effect.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="oras_layer-history"></a>history |  Overrides the `created_by` history entry recorded for this layer.<br><br>By default the layer records one entry, "bazel build <label>", so two layers with identical contents but different labels have different config digests. `history = []` records no history entry, so identical contents give identical config digests regardless of label. A single-element list is recorded verbatim. The img tool records at most one history entry per layer, so longer lists are rejected.   | List of strings | optional |  `None`  |
| <a id="oras_layer-include_runfiles"></a>include_runfiles |  Whether to include runfiles for executable targets. When True (default), executables in srcs will include their runfiles tree. When False, only the executable file itself is included, without runfiles.<br><br>Either way, any additional default outputs of the target (the rest of `DefaultInfo.files` beyond the executable) are copied into the layer, placed relative to the executable, as configured by `extra_default_outputs`.   | Boolean | optional |  `None`  |
| <a id="oras_layer-media_type"></a>media_type |  Override the layer media type. By default, the media type is auto-detected from the compression algorithm.   | String | optional |  `None`  |
| <a id="oras_layer-multi_file_layout"></a>multi_file_layout |  How to place a non-executable src that produces MORE THAN ONE default output.<br><br>- `"package_relative"` (default): treat the path key as a directory and place each file inside it,   preserving its path relative to the producing target's package. - `"flatten"`: place each file directly in the directory by basename (restores the older behavior).<br><br>A src that produces a single output is placed exactly at its path key, regardless of this setting. To opt out of that shortcut, end the path key with "/": it then always denotes a directory, and a single output is laid out inside it just like multiple outputs would be.   | String | optional |  `None`  |
| <a id="oras_layer-package_metadata"></a>package_metadata |  <a href="https://bazel.build/reference/be/common-definitions#common.package_metadata">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_layer-restricted_to"></a>restricted_to |  <a href="https://bazel.build/reference/be/common-definitions#common.restricted_to">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_layer-root_srcs"></a>root_srcs |  Install rules_pkg mappings relative to the image root. Accepts pkg_files, pkg_mkdirs, pkg_mklink and pkg_filegroup targets using rules_pkg_providers (rules_pkg 2.0). Package mode, uid, gid, user and group override layer defaults. Explicit file_metadata takes precedence by field. Symlink targets are preserved verbatim.   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="oras_layer-soci"></a>soci |  Whether to emit a SOCI ztoc (table of contents) for this layer. If set to 'auto', uses the global default //img/settings:soci setting. When enabled and the layer is gzip-compressed, a ztoc is produced in the layer action and recorded on the SingleLayerInfo provider, so images that build a SOCI Index Manifest v2 can reuse it instead of regenerating it. Non-gzip layers never emit a ztoc.   | String | optional |  `None`  |
| <a id="oras_layer-symlinks"></a>symlinks |  Symlinks to create in the layer. Keys are symlink paths in the image, values are the targets they point to.   | <a href="https://bazel.build/rules/lib/core/dict">Dictionary: String -> String</a> | optional |  `None`  |
| <a id="oras_layer-tags"></a>tags |  <a href="https://bazel.build/reference/be/common-definitions#common.tags">Inherited rule attribute</a>   | List of strings; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_layer-target_compatible_with"></a>target_compatible_with |  <a href="https://bazel.build/reference/be/common-definitions#common.target_compatible_with">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="oras_layer-testonly"></a>testonly |  <a href="https://bazel.build/reference/be/common-definitions#common.testonly">Inherited rule attribute</a>   | Boolean; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `None`  |
| <a id="oras_layer-title"></a>title |  Optional value for org.opencontainers.image.title. If left empty, the title is derived from the target name.   | String; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  `""`  |
| <a id="oras_layer-toolchains"></a>toolchains |  <a href="https://bazel.build/reference/be/common-definitions#common.toolchains">Inherited rule attribute</a>   | <a href="https://bazel.build/concepts/labels">List of labels</a> | optional |  `None`  |
| <a id="oras_layer-tree_artifact_handling"></a>tree_artifact_handling |  How to handle duplicate tree artifacts (directories) in the layer. If set to 'full', each tree artifact is stored at its intended path (no deduplication). If set to 'deduplicate_symlink', duplicate tree artifacts are replaced with symlinks to the first occurrence. If set to 'auto', uses the global default from --@rules_img//img/settings:layer_tree_artifact_handling. When file metadata is configured, trees are stored in full so path-specific metadata is preserved. Regular files with identical contents and metadata still deduplicate.   | String | optional |  `None`  |
| <a id="oras_layer-visibility"></a>visibility |  The visibility to be passed to this macro's exported targets. It always implicitly includes the location where this macro is instantiated, so this attribute only needs to be explicitly set if you want the macro's targets to be additionally visible somewhere else.   | <a href="https://bazel.build/concepts/labels">List of labels</a>; <a href="https://bazel.build/reference/be/common-definitions#configurable-attributes">nonconfigurable</a> | optional |  |
| <a id="oras_layer-zstd_chunked"></a>zstd_chunked |  Whether to use the zstd:chunked format. If set to 'auto', uses the global default zstd_chunked setting. When enabled, the layer is written with content-defined chunks and a table of contents, so compatible runtimes (podman, CRI-O) can fetch and deduplicate individual chunks. Requires zstd compression and cannot be combined with estargz.   | String | optional |  `None`  |


