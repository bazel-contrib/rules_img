"""Analysis tests for which build of a signer plugin a deploy rule ships.

A signing_config builds its plugin for the host and the target platform. The
deploy rule ships the build matching its tool_cfg, and fails if that build is
a placeholder (a plugin module without a binary for the platform) or was made
in another configuration than the pusher.
"""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")

_PLATFORMS = "//command_line_option:platforms"
_PLUGINS_PREFIX = "++rules_img_private++/sign_plugins/"

def _fake_signer_impl(ctx):
    exe = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.write(exe, "#!/bin/sh\nexit 0\n", is_executable = True)
    providers = [DefaultInfo(executable = exe)]
    if ctx.attr.unavailable:
        # The marker the signer modules' unavailable_signer rule returns.
        providers.append(OutputGroupInfo(rules_img_signer_unavailable = depset([exe])))
    return providers

fake_signer = rule(
    implementation = _fake_signer_impl,
    attrs = {"unavailable": attr.bool()},
    executable = True,
)

def _ships_plugin_impl(ctx):
    env = analysistest.begin(ctx)
    target = analysistest.target_under_test(env)
    plugins = [
        s
        for s in target[DefaultInfo].default_runfiles.root_symlinks.to_list()
        if s.path.startswith(_PLUGINS_PREFIX)
    ]
    asserts.equals(env, 1, len(plugins), "shipped plugins: {}".format([s.path for s in plugins]))
    if plugins:
        asserts.equals(env, ctx.attr.expected_plugin, plugins[0].target_file.basename)
    return analysistest.end(env)

_ships_plugin_test = analysistest.make(
    _ships_plugin_impl,
    attrs = {"expected_plugin": attr.string()},
    config_settings = {_PLATFORMS: str(Label("//tests/signing:unsupported_platform"))},
)

_ships_plugin_same_cfg_test = analysistest.make(
    _ships_plugin_impl,
    attrs = {"expected_plugin": attr.string()},
)

def _fails_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, ctx.attr.expected_error)
    return analysistest.end(env)

_fails_on_unsupported_test = analysistest.make(
    _fails_impl,
    attrs = {"expected_error": attr.string()},
    config_settings = {_PLATFORMS: str(Label("//tests/signing:unsupported_platform"))},
    expect_failure = True,
)

_fails_test = analysistest.make(
    _fails_impl,
    attrs = {"expected_error": attr.string()},
    expect_failure = True,
)

def plugin_cfg_test_suite(name):
    """Defines the plugin build selection tests.

    Args:
        name: name of the test suite.
    """

    # The default (host) build is shipped even if the target platform has no
    # plugin binary.
    _ships_plugin_test(
        name = name + "_host_on_unsupported_target",
        target_under_test = ":push_tool_host",
        expected_plugin = "signer_supported",
    )

    # tool_cfg = "target" ships the target build...
    _ships_plugin_same_cfg_test(
        name = name + "_target",
        target_under_test = ":push_tool_target",
        expected_plugin = "signer_supported",
    )

    # ...and fails if that is a placeholder.
    _fails_on_unsupported_test(
        name = name + "_target_unavailable",
        target_under_test = ":push_tool_target",
        expected_error = "has no binary for the target platform",
    )

    # ...or if the signing_config is configured for other platforms than the
    # pusher, as it is through the push_spec of an image with a platform.
    _fails_test(
        name = name + "_target_other_cfg",
        target_under_test = ":deploy_other_platform_target",
        expected_error = "must be configured like the pusher",
    )

    native.test_suite(
        name = name,
        tests = [
            name + "_host_on_unsupported_target",
            name + "_target",
            name + "_target_unavailable",
            name + "_target_other_cfg",
        ],
    )
