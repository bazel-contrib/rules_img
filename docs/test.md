<!-- Generated with Stardoc: http://skydoc.bazel.build -->

Public API for testing container images.

```python
load("@rules_img//img:test.bzl", "image_size_test", "image_structure_test")
```

<a id="image_size_test"></a>

## image_size_test

<pre>
load("@rules_img//img:test.bzl", "image_size_test")

image_size_test(<a href="#image_size_test-name">name</a>, <a href="#image_size_test-deploy_tool">deploy_tool</a>, <a href="#image_size_test-image">image</a>, <a href="#image_size_test-max_duplicated_bytes">max_duplicated_bytes</a>, <a href="#image_size_test-max_wasted_bytes">max_wasted_bytes</a>, <a href="#image_size_test-tool_cfg">tool_cfg</a>)
</pre>

Budgets the wasted and duplicated bytes an image ships across its layers.

`image_size_test` replays the image's per-layer mtrees in layer order -- the
test itself never reads a layer blob -- and fails when a budget is exceeded:

- **Wasted bytes** (`max_wasted_bytes`): file bytes shipped in a layer that a
  later layer shadows with an overwrite, a whiteout (`.wh.<name>`), or an
  opaque whiteout (`.wh..wh..opq`). They are pulled with every image but are
  unreachable in the final filesystem.
- **Duplicated bytes** (`max_duplicated_bytes`): identical file content (by
  `sha256digest`) live at multiple paths, counted once per extra copy. A
  hardlink group ships its content once however many names point at it, and
  symlinks carry no file bytes, so neither inflates the count.

Both are counted in uncompressed tar entry sizes, so they are larger than the
compressed bytes a registry reports for the same layers. At least one budget
must be set. On failure the test lists the largest offenders, each attributed to
the layer that wrote the bytes and the layer that shadowed them (with the
producing target where the layer history records it).

The `image` must be a rules_img `image_manifest` or `image_index`; for an
index, every single-platform child image is checked.

Every layer must expose its filesystem content, otherwise the test fails with an
"incomplete layer metadata" error rather than silently passing on a subset of
the image. In particular a base image pulled with the default
`layer_handling = "shallow"` never fetches its layer blobs, so it has no mtree
to replay: pull it with `layer_handling = "eager"` to make an image on top of it
measurable.

Example:

```python
load("@rules_img//img:test.bzl", "image_size_test")

image_size_test(
    name = "app_size_test",
    image = ":app",
    max_wasted_bytes = "10MiB",
)
```

**ATTRIBUTES**


| Name  | Description | Type | Mandatory | Default |
| :------------- | :------------- | :------------- | :------------- | :------------- |
| <a id="image_size_test-name"></a>name |  A unique name for this target.   | <a href="https://bazel.build/concepts/labels#target-names">Name</a> | required |  |
| <a id="image_size_test-deploy_tool"></a>deploy_tool |  Optional label of a deploy tool target providing `DeployToolInfo` (created with `img_deploy_tool` from `@rules_img//img:deploy_tool.bzl`). When set, overrides `tool_cfg`.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_size_test-image"></a>image |  Image to check: a rules_img image_manifest or image_index.   | <a href="https://bazel.build/concepts/labels">Label</a> | required |  |
| <a id="image_size_test-max_duplicated_bytes"></a>max_duplicated_bytes |  Budget for duplicated bytes (identical file content live at multiple paths, counted once per extra copy).<br><br>A byte count, optionally with a `KiB`/`MiB`/`GiB`/`TiB` suffix (e.g. `"10000000"`, `"512MiB"`). Empty (the default) leaves duplicated bytes unchecked; the measured value is still reported.   | String | optional |  `""`  |
| <a id="image_size_test-max_wasted_bytes"></a>max_wasted_bytes |  Budget for wasted bytes (shipped file bytes shadowed by a later layer).<br><br>A byte count, optionally with a `KiB`/`MiB`/`GiB`/`TiB` suffix (e.g. `"10000000"`, `"512MiB"`). Empty (the default) leaves wasted bytes unchecked; the measured value is still reported.   | String | optional |  `""`  |
| <a id="image_size_test-tool_cfg"></a>tool_cfg |  Configuration of the launcher and `img` executable.<br><br>Available options: - **`exec`** (default): The executable matches the platform the test runs on, which can differ from the host platform, for example with remote execution from a macOS host to Linux workers. - **`host`**: The executable matches the host platform. - **`target`**: The executable matches the target platform(s) specified via `--platforms`.   | String | optional |  `"exec"`  |


<a id="image_structure_test"></a>

## image_structure_test

<pre>
load("@rules_img//img:test.bzl", "image_structure_test")

image_structure_test(<a href="#image_structure_test-name">name</a>, <a href="#image_structure_test-configs">configs</a>, <a href="#image_structure_test-deploy_tool">deploy_tool</a>, <a href="#image_structure_test-follow_symlinks">follow_symlinks</a>, <a href="#image_structure_test-image">image</a>, <a href="#image_structure_test-tool_cfg">tool_cfg</a>)
</pre>

Validates a container image's structure using its config JSON and mtree.

`image_structure_test` is a lightweight, hermetic analogue of
[container-structure-test](https://github.com/GoogleContainerTools/container-structure-test):
it accepts the same YAML/JSON config files, but validates the image using only its
image config JSON and its mtree filesystem listing -- it never materializes the
layer blobs into the test. Because of that, checks that require a running container
or file contents are not supported and cause a clear failure (so a migrated config
tells you exactly what won't port):

- **Supported** (`metadataTest`): env / envVars, labels, entrypoint, cmd,
  exposedPorts, volumes, workdir, user -- validated against the image config JSON.
- **Supported** (`fileExistenceTests`): path, shouldExist, permissions, uid, gid,
  isExecutableBy -- validated against the image mtree. As in
  container-structure-test (which uses `lstat`), symlinks in intermediate path
  components are resolved through the mtree (e.g. `/bin/app` on a merged-usr
  image where `/bin -> usr/bin`), while a symlink in the final component is
  checked as the link itself (mode `Lrwxrwxrwx`); a trailing slash resolves it.
  Set `follow_symlinks = True` to check symlink targets instead.
- **Rejected**: `commandTests` (require running the container), `fileContentTests`
  (require file bytes), `licenseTests` (require scanning a running container).

The `image` may be a rules_img `image_manifest` or `image_index`, a target that
exposes prebuilt `mtree` and `oci_image_config` output groups (paired positionally
in sorted order), or an OCI image layout directory (a tree artifact, e.g. a
rules_oci `oci_image`). For a multi-platform `image_index`, every config is
validated against each single-platform image.

Example:

```python
load("@rules_img//img:test.bzl", "image_structure_test")

image_structure_test(
    name = "hello_test",
    configs = ["testdata/hello.yaml"],
    image = ":hello",
)
```

**ATTRIBUTES**


| Name  | Description | Type | Mandatory | Default |
| :------------- | :------------- | :------------- | :------------- | :------------- |
| <a id="image_structure_test-name"></a>name |  A unique name for this target.   | <a href="https://bazel.build/concepts/labels#target-names">Name</a> | required |  |
| <a id="image_structure_test-configs"></a>configs |  container-structure-test config files (YAML or JSON).   | <a href="https://bazel.build/concepts/labels">List of labels</a> | required |  |
| <a id="image_structure_test-deploy_tool"></a>deploy_tool |  Optional label of a deploy tool target providing `DeployToolInfo` (created with `img_deploy_tool` from `@rules_img//img:deploy_tool.bzl`). When set, overrides `tool_cfg`.   | <a href="https://bazel.build/concepts/labels">Label</a> | optional |  `None`  |
| <a id="image_structure_test-follow_symlinks"></a>follow_symlinks |  Whether `fileExistenceTests` follow a symlink in the final path component.<br><br>- **`False`** (default): like container-structure-test (`lstat`), a symlink is checked as the link itself: it exists even if dangling, its permissions are `Lrwxrwxrwx`, and it is executable by everyone. - **`True`**: like `stat`, the checks apply to the file the symlink points at, e.g. `isExecutableBy` verifies the target's mode and a dangling symlink does not exist.<br><br>Symlinks in intermediate path components (e.g. `/bin -> usr/bin`) are resolved in both modes. Config files are unaffected and stay compatible with upstream container-structure-test; use separate targets to check the same image both ways.   | Boolean | optional |  `False`  |
| <a id="image_structure_test-image"></a>image |  Image to validate: a rules_img image_manifest/image_index, a target exposing `mtree` + `oci_image_config` output groups, or an OCI image layout directory (rules_oci).   | <a href="https://bazel.build/concepts/labels">Label</a> | required |  |
| <a id="image_structure_test-tool_cfg"></a>tool_cfg |  Configuration of the launcher and `img` executable.<br><br>Available options: - **`exec`** (default): The executable matches the platform the test runs on, which can differ from the host platform, for example with remote execution from a macOS host to Linux workers. - **`host`**: The executable matches the host platform. - **`target`**: The executable matches the target platform(s) specified via `--platforms`.   | String | optional |  `"exec"`  |


