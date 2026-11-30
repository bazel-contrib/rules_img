"""Resolves the signer plugin binary to a prebuilt download (released versions)
or the source-built go_binary (any other commit, local, or git_override).

This is self-contained: it does not depend on rules_img, so the module can be
built and released independently. The decision is driven by
`prebuilt_lockfile.json`, which is an empty list `[]` in source and is overwritten
with per-platform digests when the release archive is produced.

A released module declares no `source()` tag: its archive contains no Go sources,
so unsupported platforms report that instead of referencing a `//cmd/...` package
that is not packaged.
"""

_URL_DEFAULT = "https://github.com/bazel-contrib/rules_img/releases/download/{tag}/{basename}_{os}_{cpu}{dot}{ext}"

# goos/goarch -> Bazel platform constraints.
_OS_CONSTRAINT = {
    "linux": "@platforms//os:linux",
    "darwin": "@platforms//os:macos",
    "windows": "@platforms//os:windows",
}
_CPU_CONSTRAINT = {
    "amd64": "@platforms//cpu:x86_64",
    "arm64": "@platforms//cpu:aarch64",
    "s390x": "@platforms//cpu:s390x",
}

def _prebuilt_download_impl(rctx):
    ext = "exe" if rctx.attr.os == "windows" else ""
    dot = "." if ext else ""
    urls = [t.format(
        tag = rctx.attr.version,
        basename = rctx.attr.basename,
        os = rctx.attr.os,
        cpu = rctx.attr.cpu,
        dot = dot,
        ext = ext,
    ) for t in rctx.attr.url_templates]
    rctx.download(urls, output = "downloaded", executable = True, integrity = rctx.attr.integrity)

    # Wrap the downloaded file in native_binary so it is a runnable executable
    # target (usable as an attr.label(executable = True) / for bazel run).
    rctx.file("BUILD.bazel", """\
load("@bazel_skylib//rules:native_binary.bzl", "native_binary")

native_binary(
    name = "binary",
    src = "downloaded",
    out = "{basename}{dot}{ext}",
    visibility = ["//visibility:public"],
)
""".format(basename = rctx.attr.basename, dot = dot, ext = ext))

_prebuilt_download = repository_rule(
    implementation = _prebuilt_download_impl,
    attrs = {
        "version": attr.string(mandatory = True),
        "integrity": attr.string(mandatory = True),
        "basename": attr.string(mandatory = True),
        "os": attr.string(values = ["darwin", "linux", "windows"]),
        "cpu": attr.string(values = ["amd64", "arm64", "s390x"]),
        "url_templates": attr.string_list(default = [_URL_DEFAULT]),
    },
)

_ALIAS_TEMPLATE = """\
alias(
    name = "binary",
    actual = {actual},
    visibility = ["//visibility:public"],
)
"""

# The output group that marks a placeholder plugin (see unavailable_signer).
# rules_img checks for it by name, so neither side has to load the other's
# providers.
UNAVAILABLE_OUTPUT_GROUP = "rules_img_signer_unavailable"

def _unavailable_signer_impl(ctx):
    exe = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.write(
        output = exe,
        content = "#!/bin/sh\necho '{}' >&2\nexit 1\n".format(ctx.attr.message.replace("'", "'\\''")),
        is_executable = True,
    )
    return [
        DefaultInfo(executable = exe),
        OutputGroupInfo(**{UNAVAILABLE_OUTPUT_GROUP: depset([exe])}),
    ]

unavailable_signer = rule(
    implementation = _unavailable_signer_impl,
    doc = """Placeholder plugin for platforms without a prebuilt binary.

A signing_config builds its plugin for both the host and the target platform,
and only one of them is shipped (see tool_cfg of image_push). Resolving to this
placeholder instead of failing the select() keeps the unused build analyzable;
rules_img fails the push target if the placeholder is the one it would ship.
""",
    attrs = {"message": attr.string(mandatory = True)},
    executable = True,
)

_NO_MATCH_ERROR = (
    "no prebuilt {basename} signer plugin binary for this platform. " +
    "Released versions of the plugin publish binaries for linux (x86_64, arm64, s390x), " +
    "macOS (x86_64, arm64) and Windows (x86_64, arm64) only. To use it elsewhere, build the " +
    "plugin from source with a git_override on github.com/bazel-contrib/rules_img."
)

_UNAVAILABLE_TEMPLATE = """\
load("{bzl}", "unavailable_signer")

# Resolved on platforms without a prebuilt binary; running it prints why.
unavailable_signer(
    name = "unavailable",
    message = {message},
)

"""

def _resolved_hub_impl(rctx):
    # select_map maps "os_arch" -> download repo name (JSON; empty when no prebuilt).
    select_map = json.decode(rctx.attr.select_map)
    if not select_map:
        # No prebuilt for this version: alias straight to the source go_binary.
        rctx.file("BUILD.bazel", _ALIAS_TEMPLATE.format(actual = '"{}"'.format(rctx.attr.source)))
        return

    config_settings = []
    arms = {}
    for platform_key, repo in select_map.items():
        os, _, cpu = platform_key.partition("_")
        config_settings.append("""\
config_setting(
    name = "is_{platform}",
    constraint_values = [
        "{os_constraint}",
        "{cpu_constraint}",
    ],
)
""".format(
            platform = platform_key,
            os_constraint = _OS_CONSTRAINT[os],
            cpu_constraint = _CPU_CONSTRAINT[cpu],
        ))
        arms[":is_{}".format(platform_key)] = "@{}//:binary".format(repo)

    unavailable = ""
    if rctx.attr.source:
        arms["//conditions:default"] = rctx.attr.source
    else:
        arms["//conditions:default"] = ":unavailable"
        unavailable = _UNAVAILABLE_TEMPLATE.format(
            bzl = str(Label("//prebuilt:prebuilt.bzl")),
            message = json.encode(_NO_MATCH_ERROR.format(basename = rctx.attr.basename)),
        )

    rctx.file("BUILD.bazel", "{unavailable}{config_settings}\n{alias}".format(
        unavailable = unavailable,
        config_settings = "\n".join(config_settings),
        alias = _ALIAS_TEMPLATE.format(actual = "select(\n        {arms},\n    )".format(
            arms = json.encode_indent(arms, prefix = "        ", indent = "    "),
        )),
    ))

_resolved_hub = repository_rule(
    implementation = _resolved_hub_impl,
    attrs = {
        "select_map": attr.string(mandatory = True),
        "basename": attr.string(mandatory = True),
        "source": attr.string(
            doc = "Label of the source-built binary, or empty for a prebuilt-only (released) module.",
        ),
    },
)

_from_file = tag_class(attrs = {
    "lockfile": attr.label(mandatory = True),
    "basename": attr.string(mandatory = True, doc = "Release asset basename, e.g. 'notation'."),
    "url_templates": attr.string_list(default = [_URL_DEFAULT]),
})
_source = tag_class(attrs = {"target": attr.label(mandatory = True)})

def _impl(ctx):
    source = ""
    lockfile_entries = []
    basename = None
    url_templates = [_URL_DEFAULT]
    hub_name = None

    for mod in ctx.modules:
        for src in mod.tags.source:
            source = str(src.target)
        for ff in mod.tags.from_file:
            hub_name = mod.name + "_resolved"
            basename = ff.basename
            url_templates = ff.url_templates
            lockfile_entries = json.decode(ctx.read(ff.lockfile))

    if hub_name == None:
        fail("prebuilt_signer requires a from_file() tag")

    select_map = {}
    for item in lockfile_entries:
        os = item["os"]
        cpu = item["cpu"]
        if os not in _OS_CONSTRAINT or cpu not in _CPU_CONSTRAINT:
            continue
        repo = "{}_prebuilt_{}_{}".format(hub_name, os, cpu)
        _prebuilt_download(
            name = repo,
            version = item["version"],
            integrity = item["integrity"],
            basename = basename,
            os = os,
            cpu = cpu,
            url_templates = url_templates,
        )
        select_map["{}_{}".format(os, cpu)] = repo

    if not select_map and not source:
        fail("prebuilt_signer: {} has neither a populated prebuilt lockfile nor a source() tag".format(hub_name))

    _resolved_hub(
        name = hub_name,
        select_map = json.encode(select_map),
        basename = basename,
        source = source,
    )

    return ctx.extension_metadata(reproducible = True)

prebuilt_signer = module_extension(
    implementation = _impl,
    tag_classes = {
        "from_file": _from_file,
        "source": _source,
    },
)
