"""Layer rules for converting tar and ZIP archives to layers."""

load("@bazel_skylib//rules:common_settings.bzl", "BuildSettingInfo")
load("//img/private/common:build.bzl", "TOOLCHAINS")
load("//img/private/common:layer_helper.bzl", "allow_tar_files", "build_layer_mtree", "calculate_layer_info", "extension_to_compression", "format_config_args", "history_attr", "import_archive", "recompress_layer", "resolve_format_config", "resolve_layer_compression", "resolve_tar_format")
load("//img/private/common:media_types.bzl", "layer_file_type")
load("//img/private/common:transitions.bzl", "archive_input_transition", "reset_compact_image_transition")
load("//img/private/providers:format_config_info.bzl", "CpioConfigInfo", "ErofsConfigInfo", "Ext4ConfigInfo", "Fat32ConfigInfo", "Iso9660ConfigInfo", "ZipConfigInfo")
load("//img/private/providers:layers_info.bzl", "LayersInfo")

def _layer_from_tar_impl(ctx):
    return _layer_from_archive(ctx, "tar", optimize = ctx.attr.optimize)

def _layer_from_zip_impl(ctx):
    return _layer_from_archive(ctx, "zip")

def _layer_from_archive(ctx, source_format, optimize = False):
    from_tar = source_format == "tar"
    source_compression = extension_to_compression[ctx.file.src.extension] if from_tar else None
    layer_format = ctx.attr.format
    if layer_format == "auto":
        layer_format = ctx.attr._default_layer_format[BuildSettingInfo].value
    compression = resolve_layer_compression(ctx, layer_format)
    tar_format = resolve_tar_format(ctx, compression, layer_format = layer_format)
    tar_format_enabled = tar_format.estargz or tar_format.zstd_chunked

    # Only tar-to-tar can reuse the input or change just the compression.
    # Seekable tar formats need recompression but must keep the original
    # entries and their order unless optimization was requested.
    rewrite_entries = not from_tar or layer_format != "tar" or optimize
    keep_compression = not rewrite_entries and not tar_format_enabled and ctx.attr.compress == "auto"
    target_compression = source_compression if keep_compression else compression
    format_config = resolve_format_config(ctx, layer_format)
    output_name_extension, default_media_type = layer_file_type(layer_format, target_compression)
    media_type = ctx.attr.media_type or default_media_type
    metadata_file = ctx.actions.declare_file("{}_metadata.json".format(ctx.attr.name))

    if not rewrite_entries and not tar_format_enabled and source_compression == target_compression:
        # here, we can simply calculate the layer info (size, digest, etc.) and return.
        # The blob is the source tar as-is, so build its mtree here and pass it in.
        layer_info = calculate_layer_info(
            ctx = ctx,
            media_type = media_type,
            tar_file = ctx.file.src,
            metadata_file = metadata_file,
            estargz = False,
            annotations = ctx.attr.annotations,
            mtree = build_layer_mtree(ctx, ctx.attr.name, blob = ctx.file.src),
        )
    elif not rewrite_entries:
        # here, we recompress the tar file and calculate the layer info
        # (recompress_layer builds the mtree from the recompressed blob).
        layer_info = recompress_layer(
            ctx = ctx,
            media_type = media_type,
            tar_file = ctx.file.src,
            metadata_file = metadata_file,
            output = ctx.actions.declare_file(ctx.attr.name + output_name_extension),
            target_compression = target_compression,
            tar_format = tar_format,
            annotations = ctx.attr.annotations,
        )
    else:
        layer_info = import_archive(
            ctx = ctx,
            media_type = media_type,
            archive = ctx.file.src,
            source_format = source_format,
            metadata_file = metadata_file,
            output = ctx.actions.declare_file(ctx.attr.name + output_name_extension),
            target_compression = target_compression,
            tar_format = tar_format,
            annotations = ctx.attr.annotations,
            layer_format = layer_format,
            format_args = format_config_args(layer_format, format_config),
        )

    return [
        DefaultInfo(
            files = depset([layer_info.blob, layer_info.metadata]),
        ),
        OutputGroupInfo(
            layer = depset([layer_info.blob]),
            metadata = depset([layer_info.metadata]),
            mtree = depset([layer_info.mtree]),
        ),
        LayersInfo(layers = [layer_info]),
    ]

def _archive_attrs():
    return {
        "history": history_attr(),
        "src": attr.label(
            mandatory = True,
            allow_single_file = allow_tar_files,
            cfg = reset_compact_image_transition,
            doc = """The tar file to convert into a layer. Must be a valid tar file (optionally compressed).""",
        ),
        "compress": attr.string(
            default = "auto",
            values = ["auto", "gzip", "zstd", "none"],
            doc = """Compression algorithm to use. If set to 'auto', it keeps the existing compression, unless the layer is being optimized.""",
        ),
        "optimize": attr.bool(
            doc = """If set, rewrites the tar file to deduplicate it's contents.
This is useful for reducing the size of the image, but will take extra time and space to store the optimized layer.""",
        ),
        "estargz": attr.string(
            default = "auto",
            values = ["auto", "enabled", "disabled"],
            doc = """Whether to use estargz format. If set to 'auto', uses the global default estargz setting.
When enabled, the layer will be optimized for lazy pulling and will be compatible with the estargz format.""",
        ),
        "zstd_chunked": attr.string(
            default = "auto",
            values = ["auto", "enabled", "disabled"],
            doc = """Whether to use the zstd:chunked format. If set to 'auto', uses the global default zstd_chunked setting.
When enabled, the layer is written with content-defined chunks and a table of contents, so
compatible runtimes (podman, CRI-O) can fetch and deduplicate individual chunks.
Requires zstd compression and cannot be combined with estargz.""",
        ),
        "format": attr.string(
            default = "auto",
            values = ["auto", "tar", "erofs", "ext4", "fat32", "iso9660", "cpio", "zip"],
            doc = """Container format of the layer blob. If set to 'auto', uses the global default
--@rules_img//img/settings:layer_format setting.

'erofs' converts the tar into a mountable EROFS filesystem image. That always rewrites the
layer (a format change cannot preserve the source blob) and defaults to `compress = "none"`,
since the resulting blob is mountable as it is. See docs/erofs-layers.md for what a
filesystem image means for the layers below it.

'ext4' converts the tar into an ext4 filesystem image the same way (always rewritten, never
compressed). Like every ext4 layer, it is not a valid OCI layer: use it on its own. The options
that only apply to tar layers (`compress`, `estargz`, `zstd_chunked`) are ignored. See docs/filesystems.md.

'iso9660' converts the tar into an ISO 9660 image the same way (always rewritten, never compressed), with the
Rock Ridge, Joliet and UDF extensions and El Torito boot entries configurable through an `iso9660_config` target.
'fat32' converts the tar into a FAT32 filesystem image the same way (always rewritten, never
compressed). It is not a valid OCI layer either. FAT cannot store symbolic links, device nodes and
FIFOs, so a tar with such entries fails. The options that only apply to tar layers are ignored.

'zip' creates a standalone ZIP archive. Set format_config to a zip_config target to change the compression.

'cpio' converts the tar into a cpio archive in the newc format (an initramfs) the same way. It is
left uncompressed unless `compress` asks for `gzip` or `zstd`, which the kernel unpacks as it is.
Like an ext4 layer, it is not a valid OCI layer, and `estargz` and `zstd_chunked` are ignored.""",
        ),
        "format_config": attr.label(
            providers = [[Ext4ConfigInfo], [Fat32ConfigInfo], [Iso9660ConfigInfo], [CpioConfigInfo], [ZipConfigInfo], [ErofsConfigInfo]],
            doc = """Options of the filesystem image the layer is written as: an `ext4_config` target
for `format = "ext4"`, a `fat32_config` target for `format = "fat32"`, an `iso9660_config` target for `format = "iso9660"`, a `zip_config` target for `format = "zip"`, a `cpio_config` target for `format = "cpio"`, or an `erofs_config` target
for `format = "erofs"`.

Without it, every option of the format is left at its default. A config for a format other
than the layer's own is a configuration error, since it would silently have no effect.""",
        ),
        "annotations": attr.string_dict(
            default = {},
            doc = """Annotations to add to the layer metadata as key-value pairs.""",
        ),
        "media_type": attr.string(
            default = "",
            doc = """Override layer media type. Use e.g. \"application/vnd.cncf.helm.chart.content.v1.tar\" for Helm charts.""",
        ),
        "_default_compression": attr.label(
            default = Label("//img/settings:compress"),
            providers = [BuildSettingInfo],
        ),
        "_default_estargz": attr.label(
            default = Label("//img/settings:estargz"),
            providers = [BuildSettingInfo],
        ),
        "_default_zstd_chunked": attr.label(
            default = Label("//img/settings:zstd_chunked"),
            providers = [BuildSettingInfo],
        ),
        "_default_layer_format": attr.label(
            default = Label("//img/settings:layer_format"),
            providers = [BuildSettingInfo],
        ),
        "_erofs_inline_threshold": attr.label(
            default = Label("//img/settings:erofs_inline_threshold"),
            providers = [BuildSettingInfo],
        ),
        "_cpio_deduplicate": attr.label(
            default = Label("//img/settings:cpio_deduplicate"),
            providers = [BuildSettingInfo],
        ),
        "_ext4_deduplicate": attr.label(
            default = Label("//img/settings:ext4_deduplicate"),
            providers = [BuildSettingInfo],
        ),
        "_iso9660_rock_ridge": attr.label(
            default = Label("//img/settings:iso9660_rock_ridge"),
            providers = [BuildSettingInfo],
        ),
        "_iso9660_deduplicate": attr.label(
            default = Label("//img/settings:iso9660_deduplicate"),
            providers = [BuildSettingInfo],
        ),
        "_erofs_synthetic_directories": attr.label(
            default = Label("//img/settings:erofs_synthetic_directories"),
            providers = [BuildSettingInfo],
        ),
        "_compression_jobs": attr.label(
            default = Label("//img/settings:compression_jobs"),
            providers = [BuildSettingInfo],
        ),
        "_compression_level": attr.label(
            default = Label("//img/settings:compression_level"),
            providers = [BuildSettingInfo],
        ),
        "_zstd_window_log": attr.label(
            default = Label("//img/settings:zstd_window_log"),
            providers = [BuildSettingInfo],
        ),
        "_mtree_path_prefix": attr.label(
            default = Label("//img/settings:mtree_path_prefix"),
            providers = [BuildSettingInfo],
        ),
        "_mtree_options": attr.label(
            default = Label("//img/settings:mtree_options"),
            providers = [BuildSettingInfo],
        ),
        "_mtree_layer_layout": attr.label(
            default = Label("//img/settings:mtree_layer_layout"),
            providers = [BuildSettingInfo],
        ),
    }

def _zip_attrs():
    attrs = _archive_attrs()
    attrs.pop("optimize")
    attrs["src"] = attr.label(
        mandatory = True,
        allow_single_file = [".zip"],
        cfg = archive_input_transition,
        doc = "ZIP archive containing stored or Deflate-compressed entries.",
    )
    attrs["format"] = attr.string(
        default = "auto",
        values = ["auto", "tar", "erofs", "ext4", "fat32", "iso9660", "cpio", "zip"],
        doc = "Output format. By default, use the global layer_format setting (tar).",
    )
    attrs["compress"] = attr.string(
        default = "auto",
        values = ["auto", "gzip", "zstd", "none"],
        doc = "Outer compression of the output layer. ZIP output uses zip_config instead.",
    )
    return attrs

layer_from_zip = rule(
    implementation = _layer_from_zip_impl,
    doc = """Build a layer from the entries of a ZIP archive.

The layer tool reads the entries directly. With the default settings,
`layer_from_zip(name = "app", src = "app.zip")` creates an OCI tar layer.
Use `format = "zip"` to rebuild the archive with the selected ZIP options.
The `layer`, `metadata` and `mtree` output groups expose the results separately.
""",
    attrs = _zip_attrs(),
    toolchains = TOOLCHAINS,
    provides = [LayersInfo],
)

layer_from_tar = rule(
    implementation = _layer_from_tar_impl,
    doc = """Creates a container image layer from an existing tar archive.

This rule converts tar files into container image layers, useful for incorporating
pre-built artifacts, third-party distributions, or legacy build outputs.

The rule can:
- Use tar files as-is or recompress them
- Optimize tar contents by deduplicating files
- Add annotations to the layer metadata

Example:

```python
load("@rules_img//img:layer.bzl", "layer_from_tar")

# Use an existing tar file as a layer
layer_from_tar(
    name = "third_party_layer",
    src = "@third_party_lib//:lib.tar.gz",
)

# Optimize and recompress
layer_from_tar(
    name = "optimized_layer",
    src = "//legacy:build_output.tar",
    optimize = True,  # Deduplicate contents
    compress = "zstd",  # Use zstd compression
)

# Add metadata annotations
layer_from_tar(
    name = "annotated_layer",
    src = "//vendor:dependencies.tar.gz",
    annotations = {
        "org.opencontainers.image.title": "Vendor Dependencies",
        "org.opencontainers.image.version": "1.2.3",
    },
)
```

### Output groups

- `mtree`: a single [mtree](https://man.freebsd.org/cgi/man.cgi?mtree(5)) text file
""",
    attrs = _archive_attrs(),
    toolchains = TOOLCHAINS,
    provides = [LayersInfo],
)
