"""Regressions for the difference between a policy plan and its physical layers."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("@rules_img//img:providers.bzl", "LayersInfo")

# The same native supplier used in //tests/layering:empty_runfiles_repo.bzl.
# buildifier: disable=bzl-visibility
load("@rules_python//python/private:py_internal.bzl", "py_internal")
load("@rules_runfiles_group//runfiles_group:describe.bzl", "describe")

_EntriesInfo = provider("Ordered test contributions.", fields = ["entries"])

def _binary(ctx):
    exe = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.write(exe, "#!/bin/sh\nexit 0\n", is_executable = True)
    seed = py_internal.merge_runfiles_with_generated_inits_empty_files_supplier(
        ctx = ctx,
        runfiles = ctx.runfiles(files = [exe, ctx.file._seed]),
    )
    payload = depset(ctx.files.payload)
    bytecode = depset([ctx.file._bytecode])
    runfiles = seed.merge(ctx.runfiles(transitive_files = depset(transitive = [payload, bytecode])))
    return [
        DefaultInfo(executable = exe, runfiles = runfiles),
        _EntriesInfo(entries = [
            describe.entry(name = "test#empty", content = depset(), rank = -3),
            describe.entry(name = "test#payload", content = payload, rank = -2),
            describe.entry(name = "test#bytecode", content = bytecode, rank = -1),
            describe.entry(name = ctx.label, content = seed),
        ]),
    ]

def _describe(target, ctx):
    return describe.node(add = target[_EntriesInfo].entries, executable_group = ctx.label)

describer = describe.make_describer_rule(describe = _describe)

binary = rule(
    implementation = _binary,
    executable = True,
    attrs = {
        "payload": attr.label_list(allow_files = True),
        "_aspect_rule_hints": attr.label_list(default = [":description"]),
        "_bytecode": attr.label(default = ":bytecode", allow_single_file = True),
        "_runfiles_group_attrs": attr.string_list(default = []),
        "_seed": attr.label(default = ":seed", allow_single_file = True),
    },
)

def _archive_test(ctx):
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    layers = [t[LayersInfo].layers for t in ctx.attr.pair]
    expected = [3, 2] if ctx.attr.check_init else [3, 3]
    if [len(group) for group in layers] != expected:
        fail("expected {} emitted layers for {}".format(expected, ctx.attr.pair))
    inputs = []
    checks = ["#!/bin/sh", "set -eu"]
    if ctx.attr.check_init:
        for group in layers:
            blobs = [layer.blob for layer in group]
            inputs.extend(blobs)
            checks.append("""for blob in {blobs}; do tar tf "$blob"; done > "$TEST_TMPDIR/paths"
grep -F '/pkg/__init__.pyc' "$TEST_TMPDIR/paths"
grep -F '/other/__init__.py' "$TEST_TMPDIR/paths"
if grep -q '/pkg/__init__[.]py$' "$TEST_TMPDIR/paths"; then exit 1; fi""".format(blobs = " ".join([f.short_path for f in blobs])))
    else:
        # The payload's two files occur in opposite depset orders.
        inputs = [group[0].blob for group in layers]
        for name in ["data", "module.py"]:
            checks.append("tar tf {} | grep -F '/pkg/{}'".format(inputs[0].short_path, name))
        checks.append("cmp {} {}".format(inputs[0].short_path, inputs[1].short_path))
    ctx.actions.write(script, "\n".join(checks) + "\n", is_executable = True)
    return [DefaultInfo(executable = script, runfiles = ctx.runfiles(files = inputs))]

archive_test = rule(
    implementation = _archive_test,
    test = True,
    attrs = {"check_init": attr.bool(), "pair": attr.label_list()},
)

def _report_test(ctx):
    env = analysistest.begin(ctx)
    target = analysistest.target_under_test(env)
    report = target[OutputGroupInfo].runfiles_groups.to_list()[0]
    action = [a for a in analysistest.target_actions(env) if report in a.outputs.to_list()][0]
    plan = json.decode(action.content)
    asserts.equals(env, [None, 0, 1, 2], [g.get("layer_index") for g in plan["groups"]])
    emitted = plan.get("layers", [])
    asserts.equals(env, [1, 2, 3], [layer["group_index"] for layer in emitted])
    asserts.equals(env, [layer.blob.path for layer in target[LayersInfo].layers], [layer["archive"] for layer in emitted])
    return analysistest.end(env)

report_test = analysistest.make(_report_test)
