"""Helpers for shipping sign_setting config files into deploy binary runfiles.

sign_setting config files live in a single fixed runfiles area with unique
basenames, discovered at deploy time by the `img` tool (by content digest, so
basenames only need to be collision-free). Each producing file's Bazel output
path is globally unique, so sha256(path) is a safe, stable basename.
"""

load("@sha256.bzl", "sha256")

# Fixed runfiles area for sign_setting config files. Kept separate from the
# per-target image area so the deploy tool can always find it at one location.
SIGN_SETTINGS_PREFIX = "++rules_img_private++/sign_settings/"

def add_sign_setting_symlinks(ctx, root_symlinks, sign_config_infos):
    """Add fixed-area root symlinks for sign_setting config files and their plugins.

    A signing_config builds its plugin for the host and for the target platform.
    This ships the build that runs next to the pusher: the host one unless the
    rule's `tool_cfg` is "target".

    Args:
        ctx: Rule context of the deploy rule (with a `tool_cfg` attribute).
        root_symlinks: dict mapping symlink path -> File, mutated in place.
        sign_config_infos: list of SigningConfigInfo. Entries whose config_file
            is None (the unset sentinel) are ignored.

    Returns:
        A list of runfiles objects (the plugins' runfiles) to merge into the
        deploy binary's runfiles.
    """
    tool_cfg = ctx.attr.tool_cfg
    plugin_runfiles = []
    for info in sign_config_infos:
        if info == None or info.config_file == None:
            continue
        basename = sha256(info.config_file.path)
        root_symlinks[SIGN_SETTINGS_PREFIX + basename] = info.config_file
        if info.plugins == None:
            continue  # a host command, resolved on $PATH at deploy time
        plugin = info.plugins[tool_cfg]
        exe = plugin.executable
        if plugin.unavailable:
            fail(("{rule}: the signer plugin of {config} has no binary for the {cfg} platform, " +
                  "which tool_cfg = \"{tool_cfg}\" ships ({exe}). Use a tool_cfg whose platform the plugin " +
                  "supports, or build the plugin from source.").format(
                rule = ctx.label,
                config = info.config_file.owner,
                cfg = tool_cfg,
                tool_cfg = tool_cfg,
                exe = exe.short_path,
            ))
        if tool_cfg == "target" and not exe.is_source and exe.root.path != ctx.bin_dir.path:
            # The target build follows the configuration the signing_config was
            # reached in, e.g. an image's platforms when it comes from a
            # push_spec. That need not be the pusher's.
            fail(("{rule}: with tool_cfg = \"target\", {config} must be configured like the " +
                  "pusher, but its plugin was built in {theirs} instead of {ours} (for example because it " +
                  "is set on the image_push_spec of an image built for other platforms). Set sign_setting " +
                  "on this rule instead, or use tool_cfg = \"host\".").format(
                rule = ctx.label,
                config = info.config_file.owner,
                theirs = exe.root.path,
                ours = ctx.bin_dir.path,
            ))
        root_symlinks[info.plugin_path] = exe
        plugin_runfiles.append(plugin.runfiles)
    return plugin_runfiles
