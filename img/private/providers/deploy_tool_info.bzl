"""Defines providers for tools used during deployment."""

DOC = """\
Information about tools used during deployment.
"""

FIELDS = dict(
    img_deploy_exe = "The img deploy tool executable.",
    launcher_template = "The hermetic-launcher template executable, used when the launcher is not compiled from source.",
    launcher_build_mode = "How the launcher is built: `auto`, `source` or `prebuilt`.",
)

DeployToolInfo = provider(
    doc = DOC,
    fields = FIELDS,
)
