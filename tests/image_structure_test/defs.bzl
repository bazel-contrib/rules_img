"""Test helpers for image_structure_test."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("@rules_img//img:providers.bzl", "ImageManifestInfo")

def _mtree_config_output_groups_impl(ctx):
    info = ctx.attr.image[ImageManifestInfo]
    return [OutputGroupInfo(
        mtree = depset([info.mtree]),
        oci_image_config = depset([info.config]),
    )]

mtree_config_output_groups = rule(
    implementation = _mtree_config_output_groups_impl,
    attrs = {
        "image": attr.label(mandatory = True, providers = [ImageManifestInfo]),
    },
    doc = """Test helper that re-exposes an image's mtree and config JSON as the
`mtree` and `oci_image_config` output groups (and provides nothing else), to
exercise the output-group source of the image_structure_test aspect.""",
)

def _simple_binary_impl(ctx):
    exe = ctx.actions.declare_file("{}/bin/launcher".format(ctx.label.name))
    ctx.actions.symlink(
        output = exe,
        target_file = ctx.file.binary,
        is_executable = True,
    )
    return [DefaultInfo(
        executable = exe,
        files = depset([exe]),
        runfiles = ctx.runfiles(files = ctx.files.data),
    )]

simple_binary = rule(
    implementation = _simple_binary_impl,
    attrs = {
        "binary": attr.label(allow_single_file = True, mandatory = True),
        "data": attr.label_list(allow_files = True),
    },
    executable = True,
    doc = """Minimal executable fixture with runfiles, for layer_from_binary.

Used to exercise the ImageLayerConfigInfo the layer contributes to an image's
config; the executable is never run.""",
)

def _layer_media_types_test_impl(ctx):
    env = analysistest.begin(ctx)
    image = analysistest.target_under_test(env)
    asserts.equals(
        env,
        ctx.attr.expected,
        [layer.media_type for layer in image[ImageManifestInfo].layers],
        "layer media types",
    )
    return analysistest.end(env)

layer_media_types_test = analysistest.make(
    _layer_media_types_test_impl,
    attrs = {
        "expected": attr.string_list(mandatory = True),
    },
    doc = """Checks the media types of an image's layers, in order.

The image under test is passed as `target_under_test`.""",
)
