"""Defines providers for tools used during deployment."""

DOC = """\
Information about tools used during deployment.
"""

FIELDS = dict(
    img_deploy_exe = "The img deploy tool executable.",
    launcher_platform = "The platform of the deploy tool, or None for an explicit launcher template.",
    launcher_template = "The prebuilt launcher template for the deploy platform, or None if unavailable.",
)

DeployToolInfo = provider(
    doc = DOC,
    fields = FIELDS,
)
