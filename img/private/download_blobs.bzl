"""Build rules for downloading container image blobs during build time.

This module provides the download_blobs rule which enables lazy downloading of image layers
as part of build actions rather than repository rules. This is useful for scenarios where
layer data needs to be available during builds but you want to avoid downloading all layers
upfront during repository fetching.
"""

load("@bazel_skylib//rules:common_settings.bzl", "BuildSettingInfo")
load("//img/private/common:build.bzl", "TOOLCHAIN", "TOOLCHAINS")
load("//img/private/repository_rules:registry.bzl", "get_sources_list")

def _download_blob(ctx, output):
    """Download a layer from a container registry."""
    if not output.basename.startswith("sha256_"):
        fail("invalid digest: {}".format(output.basename))
    digest = output.basename.replace("sha256_", "sha256:")

    img_toolchain_info = ctx.toolchains[TOOLCHAIN].imgtoolchaininfo

    # Convert sources dict to list of "repository@registry" strings
    sources_list = get_sources_list(ctx.attr.sources)

    # Only set REGISTRY_AUTH_FILE if an auth config is configured. A `config` label is
    # declared as an action input, so it also works in sandboxed and remote actions.
    if ctx.attr.docker_config_path and ctx.file.config:
        fail("docker_config_path and config are mutually exclusive; set only one of them")
    inputs = []
    if ctx.file.config:
        inputs.append(ctx.file.config)
        docker_config_path = ctx.file.config.path
    else:
        docker_config_path = ctx.attr.docker_config_path or ctx.attr._docker_config_path[BuildSettingInfo].value
    env = {
        # Do not inherit a host-local helper path into a potentially remote action.
        "IMG_CREDENTIAL_HELPER": "",
        "IMG_CREDENTIAL_HELPER_OCI_REGISTRY": "",
        "IMG_CREDENTIAL_HELPER_REMOTE_CACHE": "",
    }
    if docker_config_path:
        env["REGISTRY_AUTH_FILE"] = docker_config_path
    if ctx.attr._use_host_docker_config[BuildSettingInfo].value == "enabled":
        env["IMG_USE_HOST_DOCKER_CONFIG"] = "1"

    # Route the download through an OCI distribution gateway when configured. This
    # is a pull, so only the shared and pull-specific endpoints apply; the img tool
    # resolves precedence (pull-specific over shared) at runtime.
    gateway = ctx.attr._registry_gateway[BuildSettingInfo].value
    pull_gateway = ctx.attr._registry_pull_gateway[BuildSettingInfo].value
    if gateway:
        env["IMG_REGISTRY_GATEWAY"] = gateway
    if pull_gateway:
        env["IMG_REGISTRY_PULL_GATEWAY"] = pull_gateway

    # Address the registry over plain HTTP (and accept untrusted certificates)
    # when asked to, like the img tool's global --insecure flag.
    if ctx.attr._insecure[BuildSettingInfo].value == "enabled":
        env["IMG_INSECURE"] = "1"

    args = ctx.actions.args()
    args.add("download-blob")
    args.add("--digest", digest)
    args.add("--output", output)
    args.add_all(sources_list, format_each = "--source=%s")

    ctx.actions.run(
        outputs = [output],
        inputs = inputs,
        executable = img_toolchain_info.tool_exe,
        use_default_shell_env = True,
        arguments = [args],
        env = env,
        mnemonic = "DownloadBlob",
        execution_requirements = {
            "supports-path-mapping": "1",
        },
    )

def _download_blobs_impl(ctx):
    """Downloads blobs from a container registry in a build action."""
    if len(ctx.outputs.digests) == 0:
        fail("need at least one digest to pull from")

    for output in ctx.outputs.digests:
        _download_blob(ctx, output = output)

    return [
        DefaultInfo(files = depset(ctx.outputs.digests)),
        OutputGroupInfo(
            layer = depset(ctx.outputs.digests),
            # TODO...
            # metadata = depset([metadata_out]),
        ),
    ]

download_blobs = rule(
    implementation = _download_blobs_impl,
    attrs = {
        "digests": attr.output_list(
            doc = "List of digests to download.",
            mandatory = True,
        ),
        "sources": attr.string_list_dict(
            mandatory = True,
            doc = """Mapping of image repositories to lists of registries that serve them.

Each entry specifies a repository path and the registries that can serve it:
- Key: The image repository (e.g., "library/ubuntu", "my-project/my-image")
- Value: List of registries that serve this repository

All repository@registry combinations will be tried (in random order for load distribution).

If a registry list is empty, it defaults to Docker Hub (index.docker.io).""",
        ),
        "config": attr.label(
            allow_single_file = True,
            doc = """Label of a Docker-compatible registry authentication config file.

Declared as an input of the download actions. Mutually exclusive with `docker_config_path`.
The file may be uploaded to a remote cache or remote executor, so it should not contain secrets.""",
        ),
        "docker_config_path": attr.string(
            doc = """Path to Docker-compatible registry authentication config.

If neither this nor `config` is set, this falls back to `//img/settings:docker_config_path`.""",
        ),
        "_docker_config_path": attr.label(
            default = Label("//img/settings:docker_config_path"),
            providers = [BuildSettingInfo],
        ),
        "_use_host_docker_config": attr.label(
            default = Label("//img/settings:use_host_docker_config"),
            providers = [BuildSettingInfo],
        ),
        "_registry_gateway": attr.label(
            default = Label("//img/settings:registry_gateway"),
            providers = [BuildSettingInfo],
        ),
        "_registry_pull_gateway": attr.label(
            default = Label("//img/settings:registry_pull_gateway"),
            providers = [BuildSettingInfo],
        ),
        "_insecure": attr.label(
            default = Label("//img/settings:insecure"),
            providers = [BuildSettingInfo],
        ),
    },
    toolchains = TOOLCHAINS,
)
