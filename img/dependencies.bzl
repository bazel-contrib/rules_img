"""Declare runtime dependencies

These are needed for local dev, and users must install them as well.
See https://docs.bazel.build/versions/main/skylark/deploying.html#dependencies
"""

load("@bazel_tools//tools/build_defs/repo:http.bzl", _http_archive = "http_archive")
load("@bazel_tools//tools/build_defs/repo:utils.bzl", "maybe")

def http_archive(**kwargs):
    maybe(_http_archive, **kwargs)

def rules_img_dependencies():
    """Fetches external repositories required by rules_img.

    Call this in your WORKSPACE file after loading rules_img.
    In bzlmod, these dependencies are managed automatically via MODULE.bazel.
    """
    http_archive(
        name = "bazel_skylib",
        sha256 = "bc283cdfcd526a52c3201279cda4bc298652efa898b10b4db0837dc51652756f",
        urls = [
            "https://github.com/bazelbuild/bazel-skylib/releases/download/1.7.1/bazel-skylib-1.7.1.tar.gz",
            "https://mirror.bazel.build/github.com/bazelbuild/bazel-skylib/releases/download/1.7.1/bazel-skylib-1.7.1.tar.gz",
        ],
    )

    http_archive(
        name = "platforms",
        urls = [
            "https://mirror.bazel.build/github.com/bazelbuild/platforms/releases/download/0.0.11/platforms-0.0.11.tar.gz",
            "https://github.com/bazelbuild/platforms/releases/download/0.0.11/platforms-0.0.11.tar.gz",
        ],
        sha256 = "29742e87275809b5e598dc2f04d86960cc7a55b3067d97221c9abbc9926bff0f",
    )

    http_archive(
        name = "package_metadata",
        sha256 = "bfd9bc7a9932516f997d50a2770287b277bca107db285350d0485f14a1bc2203",
        strip_prefix = "supply-chain-0.0.10/metadata",
        url = "https://github.com/bazel-contrib/supply-chain/releases/download/v0.0.10/supply-chain-v0.0.10.tar.gz",
    )

    http_archive(
        name = "bazel_features",
        sha256 = "5f7f87f50584df12bbfe5e461d358b16a8e15d245a7e596011bf39aaee5f58a9",
        strip_prefix = "bazel_features-1.47.0",
        url = "https://github.com/bazel-contrib/bazel_features/releases/download/v1.47.0/bazel_features-v1.47.0.tar.gz",
    )

    # rules_pkg_providers loads rules_license in its BUILD file.
    http_archive(
        name = "rules_license",
        sha256 = "26d4021f6898e23b82ef953078389dd49ac2b5618ac564ade4ef87cced147b38",
        url = "https://github.com/bazelbuild/rules_license/releases/download/1.0.0/rules_license-1.0.0.tar.gz",
    )

    http_archive(
        name = "rules_pkg_providers",
        sha256 = "e843873d34cfc54288549536dbbf1611cd4f5b3aa717f7f853ac95db44116916",
        url = "https://github.com/bazelbuild/rules_pkg/releases/download/rules_pkg_providers-0.0.1/rules_pkg_providers-0.0.1.tgz",
    )

    http_archive(
        name = "rules_runfiles_group",
        sha256 = "a2e1d6121419ce57f3a22a12a71cbfc985fbdd983242f680801510ba2a482650",
        strip_prefix = "rules_runfiles_group-0.1.0",
        url = "https://github.com/bazel-contrib/rules_runfiles_group/releases/download/v0.1.0/rules_runfiles_group-v0.1.0.tar.gz",
    )

    # hermetic_launcher loads the C++ API even when using prebuilt launchers.
    # Use rules_cc with native cc_common support for Bazel 7 WORKSPACE builds.
    http_archive(
        name = "rules_cc",
        sha256 = "b8b918a85f9144c01f6cfe0f45e4f2838c7413961a8ff23bc0c6cdf8bb07a3b6",
        strip_prefix = "rules_cc-0.1.5",
        url = "https://github.com/bazelbuild/rules_cc/releases/download/0.1.5/rules_cc-0.1.5.tar.gz",
    )

    http_archive(
        name = "hermetic_launcher",
        sha256 = "089a451d5a7dcd003521e58d3547bec2e248ec8cdd4ded58ba393bb682d39d4f",
        url = "https://github.com/hermeticbuild/hermetic-launcher/releases/download/v1.0.0/hermetic_launcher-v1.0.0.tar.gz",
    )

    http_archive(
        name = "sha256.bzl",
        sha256 = "068dae10405e24f1df8912e1639c1b62cacddde0ac62bb421f72a7847caa093e",
        strip_prefix = "sha256.bzl-0.0.1",
        url = "https://github.com/hermeticbuild/sha256.star/releases/download/v0.0.1/sha256.bzl-v0.0.1.tar.gz",
    )
