"""Regression tests for artifact sharing and the final runfiles tree."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("@rules_img//img:providers.bzl", "ImageManifestInfo", "LayersInfo")
load("@rules_runfiles_group//runfiles_group:describe.bzl", "describe")

_PartsInfo = provider("Runfiles contributions from the fixture.", fields = ["entries"])

def _file(ctx, name, content):
    f = ctx.actions.declare_file(name)
    ctx.actions.write(f, content + "\n")
    return f

def _library(ctx):
    entries = []
    files = []
    for name, kind, rank, filename in [
        ("test#runtime", "foundation", -3, "runtime"),
        (ctx.label, "first_party", -2, "library"),
        ("test#wheel", "third_party", -1, "code"),
        ("test#wheel", "third_party", -1, "data"),
    ]:
        f = _file(ctx, filename, filename)
        files.append(f)
        entries.append(describe.entry(name = name, kind = kind, rank = rank, content = depset([f])))
    return [DefaultInfo(runfiles = ctx.runfiles(files = files)), _PartsInfo(entries = entries)]

def _describe_library(target, _ctx):
    return describe.node(add = target[_PartsInfo].entries)

library_description = describe.make_describer_rule(describe = _describe_library)

library = rule(
    implementation = _library,
    attrs = {
        "_aspect_rule_hints": attr.label_list(default = [Label(":library_description")]),
        "_runfiles_group_attrs": attr.string_list(default = []),
    },
)

def _app(ctx):
    exe = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.write(exe, "#!/bin/sh\nprintf '<%s>' \"$@\"\n", is_executable = True)
    side = _file(ctx, ctx.label.name + ".side", "side")
    entries = [
        describe.entry(name = ctx.label, content = depset([exe])),
        describe.entry(name = ctx.label, content = depset([side])),
        describe.entry(name = "test#empty", content = depset()),
        describe.entry(name = "test#also_empty", content = depset()),
    ]
    rf = ctx.runfiles(files = [side]).merge(ctx.attr.lib[DefaultInfo].default_runfiles)
    if ctx.attr.ambiguous:
        # Deliberately malformed producer. Neither extra claim is in the
        # real runfiles, so there is no source of truth for the tie.
        for f in [exe, side]:
            entries.append(describe.entry(name = ctx.label, content = ctx.runfiles(symlinks = {"extra": f})))
    if ctx.file.src:
        source = ctx.file.src
        generated = _file(ctx, source.basename, "generated")
        early = ctx.runfiles(
            files = [source],
            symlinks = {"alias": source, source.short_path: source},
            root_symlinks = {"root": source},
        )
        late = ctx.runfiles(
            files = [generated],
            symlinks = {"alias": generated},
            root_symlinks = {"root": generated, "_main/alias": side},
        )
        repeat = ctx.runfiles(symlinks = {"alias": generated}, root_symlinks = {"root": generated})

        # The policy order puts test#a before test#z. The later layer
        # must not put the source file back in the image.
        for name, part in [("test#z", early), ("test#a", late), ("test#a", repeat)]:
            entries.append(describe.entry(name = name, content = part))
        rf = rf.merge_all([early, late, repeat])
        if hasattr(exe, "is_symlink"):
            link = ctx.actions.declare_symlink("relative")
            ctx.actions.symlink(output = link, target_path = source.basename)
            entries.append(describe.entry(name = "test#link", content = depset([link])))
            rf = rf.merge(ctx.runfiles(files = [link]))
    return [DefaultInfo(executable = exe, runfiles = rf), _PartsInfo(entries = entries)]

def _describe_app(target, ctx):
    return describe.node(add = target[_PartsInfo].entries, merge_from = ["lib"], executable_group = ctx.label)

app_description = describe.make_describer_rule(describe = _describe_app)

app = rule(
    implementation = _app,
    executable = True,
    attrs = {
        "ambiguous": attr.bool(),
        "lib": attr.label(default = Label(":library")),
        "src": attr.label(allow_single_file = True),
        "_aspect_rule_hints": attr.label_list(default = [Label(":app_description")]),
        "_runfiles_group_attrs": attr.string_list(default = ["lib"]),
    },
)

def _reuse(ctx):
    left, right = [t[LayersInfo].layers for t in ctx.attr.pair]
    if len(left) != 4 or len(right) != 4:
        fail("expected runtime, library, merged wheel and launcher")
    for a, b in zip(left[:-1], right[:-1]):
        if a.metadata != b.metadata or a.blob != b.blob or a.mtree != b.mtree:
            fail("expected the same producing artifacts: {} vs {}".format(a, b))
    outputs = [t[DefaultInfo].files.to_list() for t in ctx.attr.pair]
    if len([f for f in outputs[0] if f in outputs[1]]) != 3:
        fail("expected three actual shared outputs")
    if left[-1].metadata == right[-1].metadata:
        fail("distinct launchers shared a layer")
    for target in ctx.attr.rebuilt:
        layers = target[LayersInfo].layers
        if len(layers) != 4 or any([a.metadata == b.metadata for a, b in zip(left, layers)]):
            fail("expected a rebuild for {}".format(target.label))
    return [AnalysisTestResultInfo(success = True, message = "")]

reuse_test = rule(
    implementation = _reuse,
    analysis_test = True,
    attrs = {"pair": attr.label_list(), "rebuilt": attr.label_list()},
)

def _contents(ctx):
    image = ctx.attr.image[ImageManifestInfo]
    inputs = [image.config] + [layer.blob for layer in image.layers]
    test = ctx.actions.declare_file(ctx.label.name + ".sh")

    check_link = 'test "$(readlink relative)" = payload.txt' if hasattr(image.config, "is_symlink") else ""

    entrypoint = ctx.attr.entrypoint
    runfiles = ctx.attr.runfiles_path or entrypoint + ".runfiles"

    # Only use relative links within this temporary root, as in the image.
    ctx.actions.write(test, """#!/bin/sh
set -eu
root="$TEST_TMPDIR/root"
mkdir "$root"
config='{config}'
grep -F '"Cmd":{cmd}' "$config"
grep -F '"Entrypoint":["{entrypoint}"]' "$config"
grep -F '"WorkingDir":"{working_dir}"' "$config"
if [ -n "{pwd}" ]; then
    grep -F '"PWD={pwd}"' "$config"
elif grep -F '"PWD=' "$config"; then
    exit 1
fi
for layer in {layers}; do
    tar -tf "$layer" >> "$TEST_TMPDIR/paths"
    tar -xf "$layer" -C "$root"
done
test -z "$(sort "$TEST_TMPDIR/paths" | uniq -d)"
test -x "$root{entrypoint}"
test -f "$root{runfiles}/_repo_mapping"
test "$root/app.runfiles/_main" -ef "$root{runfiles}/_main"
# Check the hard-coded loader path as well as the configured runfiles root.
cd "$root/app.runfiles/_main"
test "$(cat alias)" = side
test "$(cat ../root)" = generated
cd "{package}"
test "$(cat payload.txt)" = generated
test "$(cat conflicts.side)" = side
test "$(cat code)" = code
test "$(cat data)" = data
{check_link}
""".format(
        config = image.config.short_path,
        cmd = json.encode(ctx.attr.expected),
        entrypoint = entrypoint,
        runfiles = runfiles,
        working_dir = ctx.attr.expected_dir or runfiles + "/_main",
        pwd = ctx.attr.expected_pwd,
        layers = " ".join(["'" + f.short_path + "'" for f in inputs[1:]]),
        package = ctx.label.package,
        check_link = check_link,
    ), is_executable = True)
    return [DefaultInfo(executable = test, runfiles = ctx.runfiles(files = inputs))]

contents_test = rule(
    implementation = _contents,
    test = True,
    attrs = {
        "entrypoint": attr.string(default = "/app"),
        "expected": attr.string_list(),
        "expected_dir": attr.string(),
        "expected_pwd": attr.string(),
        "image": attr.label(),
        "runfiles_path": attr.string(),
    },
)

def _failure(ctx):
    env = analysistest.begin(ctx)
    asserts.expect_failure(env, "Ambiguous runfiles destination '_main/extra'")
    return analysistest.end(env)

ambiguity_test = analysistest.make(_failure, expect_failure = True)
