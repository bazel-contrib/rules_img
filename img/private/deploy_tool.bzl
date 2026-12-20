"""Rule used to create targets that have DeployToolInfo."""

load("@hermetic_launcher//launcher:lib.bzl", "launcher")
load("//img/private/common:default_deploy_tool.bzl", "launcher_template")
load("//img/private/common:transitions.bzl", "host_platform_transition")
load("//img/private/providers:deploy_tool_info.bzl", "DeployToolInfo")

def _img_deploy_tool_impl(ctx):
    template = ctx.file.launcher_template or launcher_template(ctx)
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = executable, target_file = ctx.file.img_deploy_exe, is_executable = True)
    return [
        DefaultInfo(
            executable = executable,
            runfiles = ctx.runfiles(files = [executable]),
        ),
        DeployToolInfo(
            img_deploy_exe = ctx.file.img_deploy_exe,
            launcher_template = template,
            launcher_platform = None if ctx.file.launcher_template else ctx.fragments.platform.platform,
        ),
        OutputGroupInfo(
            img_deploy_exe = depset([ctx.file.img_deploy_exe]),
            launcher_template = depset([template] if template else []),
        ),
    ]

_DEPLOY_TOOL = dict(
    implementation = _img_deploy_tool_impl,
    attrs = {
        "img_deploy_exe": attr.label(
            allow_single_file = True,
            mandatory = True,
        ),
        "launcher_template": attr.label(
            doc = "Explicit template to finalize instead of auto-selecting a launcher for the deploy platform.",
            allow_single_file = True,
        ),
    },
    doc = "Defines a set of tools used to deploy images.",
    executable = True,
    fragments = ["platform"],
    provides = [DeployToolInfo],
    toolchains = [config_common.toolchain_type(launcher.template_toolchain_type, mandatory = False)],
)

img_deploy_tool = rule(**_DEPLOY_TOOL)
img_deploy_tool_for_host = rule(cfg = host_platform_transition, **_DEPLOY_TOOL)
