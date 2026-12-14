"""Analysis tests for the overridable `history` attribute on `image_layer` and `layer_from_tar`."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("@bazel_skylib//rules:write_file.bzl", "write_file")
load("//img/private:layer.bzl", "image_layer")
load("//img/private:layer_from_tar.bzl", "layer_from_tar")

def _extract_history(argv):
    for i, arg in enumerate(argv):
        if arg == "--history" and i + 1 < len(argv):
            return argv[i + 1]
        if arg.startswith("--history="):
            return arg.removeprefix("--history=")
    return None

def _history_test_impl(ctx):
    env = analysistest.begin(ctx)
    mnemonic = ctx.attr.mnemonic
    actions = [a for a in analysistest.target_actions(env) if a.mnemonic == mnemonic]
    asserts.true(env, len(actions) == 1, "expected a %s action" % mnemonic)
    got = _extract_history(actions[0].argv)
    asserts.true(env, got != None, "expected --history in %s argv: %r" % (mnemonic, actions[0].argv))
    if ctx.attr.expect_default:
        name = ctx.attr.target_under_test.label.name
        asserts.true(
            env,
            got.startswith("bazel build ") and got.endswith(":" + name),
            "expected the default 'bazel build <label>' history entry, got %r" % got,
        )
    elif ctx.attr.expect_default_name:
        name = ctx.attr.target_under_test.label.name
        asserts.equals(env, "bazel build " + name, got)
    else:
        asserts.equals(env, ctx.attr.expected, got)
    return analysistest.end(env)

_history_test = analysistest.make(
    _history_test_impl,
    attrs = {
        "mnemonic": attr.string(default = "LayerTar"),
        "expected": attr.string(),
        "expect_default": attr.bool(),
        "expect_default_name": attr.bool(),
    },
)

def layer_history_test_suite(name):
    """Declare analysis tests for the `history` attribute on `image_layer` and `layer_from_tar`.

    Args:
        name: Name for the test suite.
    """
    content = name + "_content"
    write_file(
        name = content,
        out = content + ".txt",
        content = ["hello\n"],
        tags = ["manual"],
    )

    default_subject = name + "_default_subject"
    image_layer(
        name = default_subject,
        srcs = {"/app/hello.txt": ":" + content},
        tags = ["manual"],
    )

    empty_subject = name + "_empty_subject"
    image_layer(
        name = empty_subject,
        srcs = {"/app/hello.txt": ":" + content},
        history = [],
        tags = ["manual"],
    )

    explicit_subject = name + "_explicit_subject"
    image_layer(
        name = explicit_subject,
        srcs = {"/app/hello.txt": ":" + content},
        history = ["custom created_by entry"],
        tags = ["manual"],
    )

    _history_test(
        name = name + "_default_test",
        target_under_test = default_subject,
        expect_default = True,
    )
    _history_test(
        name = name + "_empty_test",
        target_under_test = empty_subject,
        expected = "",
    )
    _history_test(
        name = name + "_explicit_test",
        target_under_test = explicit_subject,
        expected = "custom created_by entry",
    )

    tar_src = name + "_src"
    write_file(
        name = tar_src,
        out = tar_src + ".tar",
        content = [],
        tags = ["manual"],
    )

    tests = [
        name + "_default_test",
        name + "_empty_test",
        name + "_explicit_test",
    ]

    # layer_from_tar across all three helpers: pass-through (LayerMetadata),
    # recompression (LayerCompress), and filesystem format (LayerErofs).
    tar_cases = [
        ("passthrough", "LayerMetadata", {}, True, False),
        ("recompress", "LayerCompress", {"compress": "gzip"}, True, False),
        ("erofs", "LayerErofs", {"format": "erofs"}, False, True),
    ]

    for suffix, mnemonic, extra_attrs, expect_default, expect_default_name in tar_cases:
        prefix = name + "_from_tar_" + suffix

        tar_default = prefix + "_default_subject"
        layer_from_tar(
            name = tar_default,
            src = ":" + tar_src,
            tags = ["manual"],
            **extra_attrs
        )

        tar_empty = prefix + "_empty_subject"
        layer_from_tar(
            name = tar_empty,
            src = ":" + tar_src,
            history = [],
            tags = ["manual"],
            **extra_attrs
        )

        tar_explicit = prefix + "_explicit_subject"
        layer_from_tar(
            name = tar_explicit,
            src = ":" + tar_src,
            history = ["custom created_by entry"],
            tags = ["manual"],
            **extra_attrs
        )

        _history_test(
            name = prefix + "_default_test",
            target_under_test = tar_default,
            mnemonic = mnemonic,
            expect_default = expect_default,
            expect_default_name = expect_default_name,
        )
        _history_test(
            name = prefix + "_empty_test",
            target_under_test = tar_empty,
            mnemonic = mnemonic,
            expected = "",
        )
        _history_test(
            name = prefix + "_explicit_test",
            target_under_test = tar_explicit,
            mnemonic = mnemonic,
            expected = "custom created_by entry",
        )

        tests.extend([
            prefix + "_default_test",
            prefix + "_empty_test",
            prefix + "_explicit_test",
        ])

    native.test_suite(
        name = name,
        tests = tests,
    )
