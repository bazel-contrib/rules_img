"""Two attributes contribute different subsets of the same described dependency."""

load("@rules_runfiles_group//runfiles_group:describe.bzl", "describe")

def _library(ctx):
    return [DefaultInfo(
        files = depset([ctx.file.jar, ctx.file.shared]),
        runfiles = ctx.runfiles(files = [ctx.file.shared, ctx.file.resource]),
    )]

def _describe_library(target, ctx):
    return describe.node(add = [describe.entry(name = ctx.label, content = target[DefaultInfo].default_runfiles)])

library_describer = describe.make_describer_rule(describe = _describe_library)

library = rule(
    implementation = _library,
    attrs = {
        "jar": attr.label(allow_single_file = True),
        "resource": attr.label(allow_single_file = True),
        "shared": attr.label(allow_single_file = True),
        "_aspect_rule_hints": attr.label_list(default = [Label(":library_description")]),
        "_runfiles_group_attrs": attr.string_list(default = []),
    },
)

def _binary(ctx):
    exe = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.write(exe, "#!/bin/sh\necho hello\n", is_executable = True)
    classpath = ctx.runfiles(transitive_files = ctx.attr.classpath[DefaultInfo].files)
    data = ctx.attr.data[DefaultInfo].default_runfiles
    return [DefaultInfo(executable = exe, runfiles = data.merge(classpath))]

def _classpath(_ctx, dep):
    return describe.entry(name = dep.label, content = dep[DefaultInfo].files)

def _data(_ctx, dep):
    return describe.entry(name = dep.label, content = dep[DefaultInfo].default_runfiles)

def _describe_binary(_target, _ctx):
    return describe.node(merge_from = [
        describe.merge_from("classpath", on_described = _classpath),
        describe.merge_from("data", on_described = _data),
    ])

binary_describer = describe.make_describer_rule(describe = _describe_binary)

binary = rule(
    implementation = _binary,
    executable = True,
    attrs = {
        "classpath": attr.label(),
        "data": attr.label(),
        "_aspect_rule_hints": attr.label_list(default = [Label(":binary_description")]),
        "_runfiles_group_attrs": attr.string_list(default = ["classpath", "data"]),
    },
)
