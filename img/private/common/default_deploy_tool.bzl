"""Select the deploy tool and build a launcher for its platform."""

load("@hermetic_launcher//launcher:lib.bzl", "launcher")

_requirements = launcher.rule_requirements()
LAUNCHER_REQUIREMENTS = struct(
    attrs = _requirements.attrs,
    fragments = _requirements.fragments + ["platform"],
    toolchains = _requirements.toolchains,
)

def launcher_template(ctx):
    """Selects a fallback template for the configured platform.

    Args:
        ctx: The deploy tool or launcher rule context.

    Returns:
        A template File, or None on platforms without prebuilt launchers.
    """
    toolchain = ctx.toolchains[launcher.template_toolchain_type]
    if not toolchain:
        return None

    # For a different platform we must supply a single template up front.
    # Use one that also supports long runfile paths.
    info = toolchain.templatetoolchaininfo
    return getattr(info, "large_template_exe", None) or info.template_exe

def rlocation_path(ctx, file):
    """Returns a runfile path for Bzlmod or a named WORKSPACE."""
    if file.short_path.startswith("../"):
        return file.short_path[3:]
    return ctx.workspace_name + "/" + file.short_path

def compile_deploy_launcher(ctx, deploy_tool, *, args, output_file):
    """Builds a launcher for the platform of the selected deploy tool.

    Args:
        ctx: The rule context.
        deploy_tool: DeployToolInfo for the executable to launch.
        args: Literal strings and Files to resolve through runfiles.
        output_file: The launcher executable to write.
    """

    # hermetic_launcher assumes "_main" for local files. WORKSPACE builds
    # use the workspace name for both the executable and its arguments.
    embedded_args = []
    transformed_args = []
    for arg in [deploy_tool.img_deploy_exe] + args:
        if type(arg) == "File":
            transformed_args.append(len(embedded_args))
            embedded_args.append(rlocation_path(ctx, arg))
        else:
            embedded_args.append(arg)

    # Source compilation always targets ctx's platform, even with template_file.
    # Different platform labels can still use the same native launcher, e.g.
    # a local test worker and a Linux target with extra constraints. A matching
    # prebuilt proves compatibility. Two missing templates do not.
    template = deploy_tool.launcher_template
    platform = getattr(deploy_tool, "launcher_platform", None)
    use_auto = platform != None and (
        platform == ctx.fragments.platform.platform or
        (template != None and template == launcher_template(ctx))
    )
    if not use_auto and template == None:
        fail("No prebuilt launcher for deploy platform {} of {}".format(platform, ctx.label))
    launcher.compile_stub(
        ctx = ctx,
        embedded_args = embedded_args,
        transformed_args = transformed_args,
        output_file = output_file,
        build_mode = "auto" if use_auto else "prebuilt",
        template_file = None if use_auto else template,
    )

def default_deploy_tool(tool_cfg):
    """Returns the label for the deploy tool based on the given configuration.

    This is a computed default for the _deploy_tool attribute.

    Args:
        tool_cfg: A string indicating the deploy tool configuration.
            "host" for the host platform tool, "target" for the target
            platform tool.
    Returns:
        A Label pointing to the resolved deploy tool.
    """
    if tool_cfg == "host":
        return Label("//img/deploy_tool/for_host")
    elif tool_cfg == "target":
        return Label("//img/deploy_tool")
    fail("Invalid tool_cfg: {}".format(tool_cfg))
