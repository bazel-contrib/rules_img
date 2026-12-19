"""Check that changes to individual data files and app code affect only their own layer."""

load("@rules_img//img:providers.bzl", "LayersInfo")

_CHANGE = "//tests/layering/testcases/runfiles_groups_stability:changed"
_COMPACT = "@rules_img//img/settings:experimental_compact_layers"

def _transition(_settings, _attr):
    return {key: {_CHANGE: key, _COMPACT: "disabled"} for key in ["before", "model", "config", "app"]}

_change = transition(implementation = _transition, inputs = [], outputs = [_CHANGE, _COMPACT])

def _impl(ctx):
    before = ctx.split_attr.layer["before"][LayersInfo].layers

    # Foundation, two ranked data buckets, application, launcher.
    # An excluded config change must leave every layer byte-identical.
    config = -1 if ctx.attr.exclude_config else 2
    app = 2 if ctx.attr.exclude_config else 3
    if len(before) != app + 2:
        fail("expected {} layers, got {}".format(app + 2, len(before)))
    blobs = []
    checks = ["set -eu", "stamp=$1", "shift"]
    for changed, index in [("model", 1), ("config", config), ("app", app)]:
        after = ctx.split_attr.layer[changed][LayersInfo].layers
        if len(after) != len(before):
            fail("layer count changed for " + changed)
        for i in range(len(before)):
            blobs.extend([before[i].blob, after[i].blob])
            condition = "cmp -s" if i == index else "! cmp -s"
            checks.append('if {} "$1" "$2"; then echo "unexpected layer {} for {} change" >&2; exit 1; fi'.format(condition, i, changed))
            checks.append("shift 2")
    checks.append('touch "$stamp"')
    stamp = ctx.actions.declare_file(ctx.label.name + ".checked")
    ctx.actions.run_shell(
        inputs = blobs,
        outputs = [stamp],
        arguments = [stamp.path] + [f.path for f in blobs],
        command = "\n".join(checks),
        mnemonic = "CheckProtectedLayerStability",
    )
    executable = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(executable, "#!/bin/sh\nexit 0\n", is_executable = True)
    return [DefaultInfo(executable = executable, runfiles = ctx.runfiles(files = [stamp]))]

stability_test = rule(
    implementation = _impl,
    test = True,
    attrs = {
        "exclude_config": attr.bool(),
        "layer": attr.label(cfg = _change),
        "_allowlist_function_transition": attr.label(default = "@bazel_tools//tools/allowlists/function_transition_allowlist"),
    },
)
