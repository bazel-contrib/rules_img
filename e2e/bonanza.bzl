"""Pinned Bonanza client and local cluster for rules_bazel_integration_test."""

load("@bazel_lib//lib:repo_utils.bzl", "repo_utils")

_COMMIT = "84398c31cbd7f410308840d53ead73ca2ba42a66"
_RELEASE = "https://github.com/bonanzabuild/bonanza/releases/download/20261229T134227Z-84398c3/"

# bb-remote-execution revision in Bonanza's MODULE.bazel.
_RUNNER = "https://github.com/buildbarn/bb-remote-execution/releases/download/20261206T130404Z-b8de922/bb_runner."
_RUNNER_SHA256 = {
    "linux_amd64": "55f03f62067acfc94f015eb4e9cb5dbbab8287d81ac706a149897d8f0bae652b",
    "linux_arm64": "b418bb7e740aaaadeac6fc98a7c03c34b04ba3f7820f650e01599a0dc9ee8377",
}

_SERVICES = [
    "bonanza_builder",
    "bonanza_fetcher",
    "bonanza_scheduler",
    "bonanza_storage_frontend",
    "bonanza_storage_shard",
    "bonanza_worker",
]

def _bonanza_binary_impl(ctx):
    platform = repo_utils.platform(ctx)
    ctx.download(
        url = _RELEASE + "sha256",
        output = "sha256",
        sha256 = "bd4c58747f396ab69b02117d3f738dd0deb86cf316ca1a5981773756cf3c341f",
    )
    hashes = {}
    for line in ctx.read("sha256").splitlines():
        if line:
            digest, path = line.split("  ")
            hashes[path.removeprefix("assets/")] = digest

    suffix = ".exe" if repo_utils.is_windows(ctx) else ""
    client = "bonanza_bazel" + suffix
    asset = "bonanza_bazel." + platform + suffix
    if asset not in hashes:
        fail("No Bonanza client for " + platform)
    ctx.download(url = _RELEASE + asset, output = client, sha256 = hashes[asset], executable = True)

    # Use the same rule compatibility patches and demo configuration as the
    # pinned release. Only the managed Linux cluster needs the demo files.
    ctx.download(
        url = "https://github.com/bonanzabuild/bonanza/archive/{}.tar.gz".format(_COMMIT),
        sha256 = "253fa94321ddd9c9fff0d851c7edfadd69c3e82a783b905c5b5accfa95c62eec",
        output = "bonanza.tar.gz",
    )
    ctx.extract(
        archive = "bonanza.tar.gz",
        stripPrefix = "bonanza-{}/patches".format(_COMMIT),
        output = "patches",
    )
    cluster = [
        "patches/rules_android/config_feature_flag.diff",
        "patches/rules_python/recursive-enum.diff",
    ]
    if platform in _RUNNER_SHA256:
        # Keep the upstream test certificates and service defaults in sync with
        # the binaries. The runner restricts their use to private Unix sockets.
        downloads = []
        for service in _SERVICES + ["bb_runner"]:
            asset = service + "." + platform
            runner = service == "bb_runner"
            downloads.append(ctx.download(
                url = _RUNNER + platform if runner else _RELEASE + asset,
                output = service,
                sha256 = _RUNNER_SHA256[platform] if runner else hashes[asset],
                executable = True,
                block = False,
            ))
            cluster.append(service)
        ctx.extract(
            archive = "bonanza.tar.gz",
            stripPrefix = "bonanza-{}/deployments/demo".format(_COMMIT),
            output = "demo",
        )
        for download in downloads:
            download.wait()
        ctx.file("demo/BUILD.bazel", """
filegroup(
    name = "config",
    srcs = glob(["*.jsonnet", "*.pem"]),
    visibility = ["//:__pkg__"],
)
""")
        cluster.append("//demo:config")

    ctx.delete("bonanza.tar.gz")
    ctx.file("BUILD.bazel", """
package(default_visibility = ["//visibility:public"])
filegroup(name = "bonanza", srcs = [%r])
filegroup(name = "cluster", srcs = %r)
""" % (client, cluster))

bonanza_binary = repository_rule(implementation = _bonanza_binary_impl)
