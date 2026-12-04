"""Defines the `signing_config` rule that describes how `img deploy` signs images."""

load("@sha256.bzl", "sha256")
load("//img/private/common:transitions.bzl", "signer_plugin_transition")
load("//img/private/providers:signing_config_info.bzl", "SigningConfigInfo")

_SIGN_TARGETS = ["roots", "child_manifests", "referrers", "sbom_attestations", "provenance"]

# Where push rules put the plugin they ship (as a root symlink), see plugin_path
# of SigningConfigInfo.
SIGN_PLUGINS_PREFIX = "++rules_img_private++/sign_plugins/"

# The output group of a placeholder plugin that has no binary for the platform
# it was built for (the unavailable_signer rule of the signer plugin modules).
UNAVAILABLE_OUTPUT_GROUP = "rules_img_signer_unavailable"

def _plugin_build(ctx, dep):
    info = dep[DefaultInfo]
    exe = info.files_to_run.executable
    if exe == None:
        fail("signing_config: tool {} is not executable".format(dep.label))
    return struct(
        executable = exe,
        runfiles = ctx.runfiles(files = [exe]).merge(info.default_runfiles),
        unavailable = OutputGroupInfo in dep and hasattr(dep[OutputGroupInfo], UNAVAILABLE_OUTPUT_GROUP),
    )

def _signing_config_impl(ctx):
    has_tool = bool(ctx.attr.tool)
    has_command = ctx.attr.tool_command != ""
    if has_tool == has_command:
        fail("signing_config requires exactly one of 'tool' (a Bazel executable) or 'tool_command' (a host tool name/path)")
    for t in ctx.attr.targets:
        if t not in _SIGN_TARGETS:
            fail("signing_config: invalid target {}; must be one of {}".format(repr(t), _SIGN_TARGETS))

    # Build the config dict in a fixed key order so json.encode is deterministic
    # (its content digest must match on every build and at deploy time).
    config = {"schema_version": 1}
    plugin_path = None
    plugins = None
    if has_tool:
        # Bazel merges the two builds into one key when host and target are
        # the same configuration.
        builds = ctx.split_attr.tool
        plugins = {
            key: _plugin_build(ctx, builds[key] if key in builds else builds.values()[0])
            for key in ("host", "target")
        }

        # Both builds are shipped under the same path, so the config file is
        # the same whichever the push rule picks. Keep a .exe suffix if either
        # build is a Windows executable: Windows needs it to run the file, and
        # it is harmless elsewhere.
        suffix = ".exe" if [p for p in plugins.values() if p.executable.extension == "exe"] else ""
        plugin_path = SIGN_PLUGINS_PREFIX + sha256(str(ctx.label)) + "/" + ctx.label.name + suffix
        config["mode"] = "rlocation"
        config["tool"] = plugin_path
    else:
        config["mode"] = "command"
        config["tool"] = ctx.attr.tool_command
    if ctx.attr.args:
        config["args"] = ctx.attr.args
    if ctx.attr.env:
        config["env"] = ctx.attr.env

    config_file = ctx.actions.declare_file(ctx.label.name + ".sign_config.json")
    ctx.actions.write(config_file, json.encode(config))

    return [
        SigningConfigInfo(
            config_file = config_file,
            plugin_path = plugin_path,
            plugins = plugins,
            targets = ctx.attr.targets,
        ),
        DefaultInfo(files = depset([config_file])),
    ]

signing_config = rule(
    implementation = _signing_config_impl,
    doc = """Configures how pushed images are signed: which signer plugin to run, and what to sign.

```python
load("@rules_img//img:signing.bzl", "signing_config")

signing_config(
    name = "sign",
    tool = "@rules_img_signer_cosign",
    targets = ["roots", "child_manifests"],
)
```

Turn signing on with `--@rules_img//img/settings:sign=enabled` and select the config with
`--@rules_img//img/settings:sign_setting=//:sign` (or the `sign` and `sign_setting` attributes of
`image_push` and `image_push_spec`). Keys and tokens come from the environment `bazel run` runs
in, never from Bazel.

See [image signing](/docs/image-signing.md) for how signing works and how to choose a plugin, and
[supply chain security](/docs/supply-chain.md) for signing and attesting SBOMs.
""",
    attrs = {
        "tool": attr.label(
            doc = """The signer plugin, as a Bazel executable, such as `@rules_img_signer_cosign` or `@rules_img_signer_notation`. Mutually exclusive with `tool_command`.

The plugin runs next to the pusher, so it is built for the host platform and for the target platform, and the push rule ships the build that matches its `tool_cfg` (by default the host one).""",
            # Not executable = True: Bazel cannot combine it with a split
            # transition (it crashes); _plugin_build checks it instead.
            allow_files = True,
            cfg = signer_plugin_transition,
        ),
        "tool_command": attr.string(
            doc = "The signer plugin, as the name or path of a command installed on the machine that pushes, resolved on `$PATH` at deploy time. Mutually exclusive with `tool`.",
        ),
        "args": attr.string_list(
            doc = "Arguments for the plugin, such as `--tlog-upload=false` for cosign. See the plugin's README.",
        ),
        "env": attr.string_dict(
            doc = "Additional (non-secret) environment variables set for the plugin. Secrets should come from the deploy-time environment instead.",
        ),
        "targets": attr.string_list(
            doc = """What to sign, any of:

* **`roots`** (default): the pushed image or index.
* **`child_manifests`**: each platform manifest of a pushed index.
* **`referrers`**: the referrers pushed with the image, such as its SBOMs.
* **`sbom_attestations`**: not a signature, but a signed in-toto attestation of each SBOM about
  the image it describes. Needs a plugin that can attest (cosign's, not Notation's).
* **`provenance`**: a signed [SLSA build provenance](https://slsa.dev/provenance/v1) attestation
  about each signed image (the roots, and with `child_manifests` each platform manifest), in the
  format of `actions/attest-build-provenance`. The plugin generates it at deploy time from the
  claims of the OIDC token it signs with, so it needs keyless signing on GitHub Actions with
  `@rules_img_signer_cosign`. It never affects the build.

Overridable at deploy time with `--sign_targets`.""",
            default = ["roots"],
            allow_empty = False,
        ),
    },
    provides = [SigningConfigInfo],
)

def _unset_signing_config_impl(_ctx):
    # Sentinel used as the default of the //img/settings:sign_setting label flag.
    # config_file == None marks "no signing configured".
    return [SigningConfigInfo(config_file = None, plugin_path = None, plugins = None, targets = [])]

unset_signing_config = rule(
    implementation = _unset_signing_config_impl,
    doc = "Sentinel signing_config meaning 'no signing configured'; the default of //img/settings:sign_setting.",
    provides = [SigningConfigInfo],
)
