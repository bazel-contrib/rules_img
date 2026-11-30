"""Provider describing how `img deploy` signs images via an external plugin."""

DOC = """\
Describes how to invoke a signer plugin, produced by the `signing_config` rule
and selected globally via `//img/settings:sign_setting` or per target via the
`sign_setting` attribute of `image_push`/`image_push_spec`.
"""

FIELDS = dict(
    config_file = "File: the deterministic sign_setting config JSON handed to `img deploy` (hashed to a content descriptor), or None for the 'unset' sentinel.",
    plugin_path = "str: the root-symlink runfiles path the config file names as the plugin, or None for host-command plugins and the unset sentinel. It is the same for both builds of the plugin, so the config file (and its digest) does not depend on which one is shipped.",
    plugins = "dict: \"host\" and \"target\" -> struct(executable, runfiles, unavailable), the plugin built for the host platform and for the target platform; None for host-command plugins and the unset sentinel. `unavailable` is True for a placeholder that has no binary for that platform. The deploy rule ships one of them, chosen by its tool_cfg.",
    targets = "list[str]: default sign-target selection (subset of \"roots\", \"child_manifests\", \"referrers\").",
)

SigningConfigInfo = provider(
    doc = DOC,
    fields = FIELDS,
)
