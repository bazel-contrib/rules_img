"""Rule used to create targets that have DeployToolInfo."""

load("//img/private/providers:deploy_tool_info.bzl", "DeployToolInfo")

def _img_deploy_tool_impl(ctx):
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = executable, target_file = ctx.file.img_deploy_exe, is_executable = True)
    return [
        DefaultInfo(
            executable = executable,
            runfiles = ctx.runfiles(files = [executable]),
        ),
        DeployToolInfo(
            img_deploy_exe = ctx.file.img_deploy_exe,
            launcher_template = ctx.file.launcher_template,
            launcher_build_mode = ctx.attr.launcher_build_mode,
        ),
        OutputGroupInfo(
            img_deploy_exe = depset([ctx.file.img_deploy_exe]),
            launcher_template = depset([ctx.file.launcher_template]),
        ),
    ]

img_deploy_tool = rule(
    implementation = _img_deploy_tool_impl,
    attrs = {
        "img_deploy_exe": attr.label(
            allow_single_file = True,
            mandatory = True,
        ),
        "launcher_template": attr.label(
            mandatory = True,
            allow_single_file = True,
            doc = "Prebuilt hermetic-launcher template used when the launcher is not compiled from source.",
        ),
        "launcher_build_mode": attr.string(
            default = "auto",
            values = ["auto", "source", "prebuilt"],
            doc = """How launchers for this tool are built.

`auto` compiles from source when a C++ toolchain is available for the target platform and uses `launcher_template` otherwise. `prebuilt` always uses `launcher_template`. `source` requires a C++ toolchain.""",
        ),
    },
    doc = "Defines a set of tools used to deploy images.",
    executable = True,
    provides = [DeployToolInfo],
)
