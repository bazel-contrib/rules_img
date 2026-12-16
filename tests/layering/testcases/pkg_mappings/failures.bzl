"""Analysis failures for invalid image_layer mappings."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")

def _mapping_failure_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, ctx.attr.expected_error)
    return analysistest.end(env)

mapping_failure_test = analysistest.make(
    _mapping_failure_impl,
    attrs = {"expected_error": attr.string()},
    expect_failure = True,
)
