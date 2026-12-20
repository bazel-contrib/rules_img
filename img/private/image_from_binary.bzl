"""Macro for packaging a *_binary target into a container image."""

load("@bazel_features//:features.bzl", "bazel_features")
load("//img/private:index.bzl", "image_index")
load("//img/private:layer_from_binary.bzl", "layer_from_binary", "layer_from_binary_layout_attrs")
load("//img/private:manifest.bzl", "image_manifest")
load("//img/private/common:layer_attrs.bzl", "layer_attrs")

# Layer settings forwarded to the layer_from_binary target under the same name.
_FORWARDED_LAYER_ATTR_NAMES = [
    "compress",
    "format",
    "format_config",
    "estargz",
    "zstd_chunked",
    "create_parent_directories",
    "tree_artifact_handling",
    "extra_default_outputs",
]

# Layer settings whose name clashes with an image_manifest attribute. They are
# exposed with a "layer_" prefix and forwarded without it.
_RENAMED_LAYER_ATTRS = {
    "layer_annotations": "annotations",
    "layer_annotations_file": "annotations_file",
    "layer_media_type": "media_type",
}

def _forwarded_layer_attrs():
    attrs = {name: layer_attrs.common[name] for name in _FORWARDED_LAYER_ATTR_NAMES}
    attrs.update(layer_from_binary_layout_attrs)
    attrs.update({
        "layer_annotations": attr.string_dict(
            doc = """\
Annotations to add to the binary layer's descriptor, as key-value pairs.
Forwarded to the `annotations` attribute of the `<name>.layer` target.
The `annotations` attribute of this macro sets manifest annotations instead.
""",
        ),
        "layer_annotations_file": attr.label(
            allow_single_file = True,
            doc = """\
File containing annotations for the binary layer's descriptor.
Forwarded to the `annotations_file` attribute of the `<name>.layer` target; see
layer_from_binary for the accepted formats.
The `annotations_file` attribute of this macro sets manifest annotations instead.
""",
        ),
        "layer_media_type": attr.string(
            doc = """\
Override the media type of the binary layer(s). By default, the media type is derived from
the layer format and compression. Forwarded to the `media_type` attribute of the
`<name>.layer` target.
""",
        ),
    })
    return attrs

def _pop_layer_kwargs(kwargs):
    """Removes the layer settings from kwargs and returns them keyed by their layer_from_binary name."""
    layer_kwargs = {}
    for name in _FORWARDED_LAYER_ATTR_NAMES + layer_from_binary_layout_attrs.keys():
        if name in kwargs:
            layer_kwargs[name] = kwargs.pop(name)
    for macro_name, layer_name in _RENAMED_LAYER_ATTRS.items():
        if macro_name in kwargs:
            layer_kwargs[layer_name] = kwargs.pop(macro_name)
    return layer_kwargs

def _image_from_binary_impl(name, binary, path, include_runfiles, infer_working_dir, layer_budget, use_runfiles_groups, policy, layers, kind, platforms, visibility, tags, **kwargs):
    tags = (tags or [])
    intermediate_tags = [] + tags
    if "manual" not in intermediate_tags:
        intermediate_tags.append("manual")
    layer_kwargs = _pop_layer_kwargs(kwargs)
    layer_from_binary(
        name = name + ".layer",
        binary = binary,
        path = path,
        include_runfiles = include_runfiles,
        infer_working_dir = infer_working_dir,
        layer_budget = layer_budget,
        use_runfiles_groups = use_runfiles_groups,
        policy = policy,
        visibility = visibility,
        tags = intermediate_tags,
        testonly = kwargs.get("testonly"),
        **layer_kwargs
    )
    layers = layers + [name + ".layer"]
    root_kind = "manifest" if kind == "manifest" or (kind == "auto" and len(platforms) < 2) else "index"

    # When the final target is an index, forward push_specs/load_specs to the index
    # instead of the intermediate manifest.
    index_extra_kwargs = {}
    if root_kind == "index" and "push_specs" in kwargs:
        index_extra_kwargs["push_specs"] = kwargs.pop("push_specs")
    if root_kind == "index" and "load_specs" in kwargs:
        index_extra_kwargs["load_specs"] = kwargs.pop("load_specs")
    if root_kind == "index" and "exec_properties" in kwargs:
        index_extra_kwargs["exec_properties"] = kwargs["exec_properties"]

    manifest_name = name if root_kind == "manifest" else name + ".manifest"
    manifest_platform = None if (root_kind == "index" or len(platforms) == 0) else platforms[0]
    image_manifest(
        name = manifest_name,
        layers = layers,
        platform = manifest_platform,
        visibility = visibility,
        tags = tags if root_kind == "manifest" else intermediate_tags,
        **kwargs
    )
    if root_kind == "index":
        image_index(
            name = name,
            manifests = [manifest_name],
            platforms = platforms,
            tags = tags,
            testonly = kwargs.get("testonly"),
            visibility = visibility,
            **index_extra_kwargs
        )

def _image_from_binary_legacy(*, name, binary, path = "", include_runfiles = True, infer_working_dir = True, layer_budget = 0, use_runfiles_groups = False, policy = None, layers = [], kind = "auto", platforms = [], visibility = None, tags = None, **kwargs):
    _image_from_binary_impl(
        name = name,
        binary = binary,
        path = path,
        include_runfiles = include_runfiles,
        infer_working_dir = infer_working_dir,
        layer_budget = layer_budget,
        use_runfiles_groups = use_runfiles_groups,
        policy = policy,
        layers = layers,
        kind = kind,
        platforms = platforms,
        visibility = visibility,
        tags = tags,
        **kwargs
    )

image_from_binary = bazel_features.globals.macro(
    doc = """Packages a *_binary target into a container image.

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

""",
    implementation = _image_from_binary_impl,
    inherit_attrs = image_manifest,
    attrs = {
        "binary": attr.label(
            doc = """The *_binary target to package into the image.

The binary's `args` and `env` attributes are extracted and applied as image configuration
(cmd and env). The `data` attribute is used for `$(location)` expansion in args and env values.

If the binary's rules describe its runfiles groups, the runfiles are split into separate layers
per group.""",
            mandatory = True,
        ),
        "path": attr.string(
            mandatory = False,
            doc = """\
Optional path of the binary inside the image.
If the path ends with a slash ("/"), the basename of the binary will be automatically appended.
If unset, this defaults to the rlocationpath of the binary (e.g., "_main/cmd/server/server_/server").
""",
        ),
        "layers": attr.label_list(
            doc = """Additional layers to include in the image.
The binary layer is automatically appended to the end of this list.""",
        ),
        "include_runfiles": attr.bool(
            default = True,
            doc = """\
Whether to include runfiles for the binary target.
When True (default), the binary's runfiles tree is included and the working directory
is set to the runfiles root. Set to False for statically linked binaries that don't
need runfiles.
""",
        ),
        "infer_working_dir": attr.bool(
            default = True,
            doc = """\
Whether to infer the image's working directory from the binary's runfiles tree.

When True (default) and `include_runfiles` is True, the working directory is set to the
main workspace directory inside the runfiles tree, which is where a binary launched
through the runfiles convention expects to run.

When False, the binary layer contributes no working directory, so the base image's
working directory is kept unless the `working_dir` attribute is set explicitly.
""",
        ),
        "layer_budget": attr.int(
            default = 0,
            doc = """\
Soft target for the total number of binary and runfiles layers.
If set to a value > 0 and the binary is split into runfiles groups, groups are merged down to this
limit using the merge algorithm from rules_runfiles_group. The algorithm respects group rank
(only merges within the same rank), do_not_merge flags, merge affinity (groups sharing an
affinity are preferred merge partners), and weight hints (lighter groups merge first).
This is a target, not a hard cap: protected policy outputs, do_not_merge groups, and rank
boundaries can prevent further merging, including at a budget of one.
0 means no limit (all groups become separate layers).
""",
        ),
        "policy": attr.label(
            doc = "Grouping policy. Defaults to the binary hint, then the workspace default_policy flag.",
        ),
        "use_runfiles_groups": attr.bool(
            default = False,
            configurable = False,
            doc = """\
Whether to split the binary's runfiles into one layer per runfiles group.
Off by default. See layer_from_binary's attribute of the same name.
""",
        ),
        "kind": attr.string(
            default = "auto",
            configurable = False,
            values = ["auto", "manifest", "index"],
            doc = """\
The kind of image to produce.

* "auto": Creates a single-platform manifest if zero or one platforms are provided, otherwise creates an index.
* "manifest": Always creates a single-platform manifest. Fails if multiple platforms are provided.
* "index": Always creates a multi-platform index.
""",
        ),
        "platforms": attr.label_list(
            doc = """\
Target platforms to build the image for.
If empty, the image is built for the current target platform.
If more than one platform is provided, an image_index is automatically created.
""",
            configurable = False,
        ),
        "platform": None,
    } | _forwarded_layer_attrs(),
) if bazel_features.globals.macro != None else _image_from_binary_legacy
