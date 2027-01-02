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
        sha256 = "cd292be4fb085ad864a8858877f7f1cd0822301891a7cacf821e227ec8d26bac",
        strip_prefix = "package_metadata-0.0.16/metadata",
        url = "https://github.com/bazel-contrib/supply-chain/releases/download/package_metadata-0.0.16/package_metadata-0.0.16.tar.gz",
    )

    http_archive(
        name = "supply_chain_tools",
        sha256 = "fa824b12637e41ef2a2c7ca842c8ba45f0b35b8ab47c32e569d40a3121a7c9ee",
        strip_prefix = "supply_chain_tools-0.0.4/tools",
        url = "https://github.com/bazel-contrib/supply-chain/releases/download/supply_chain_tools-0.0.4/supply_chain_tools-0.0.4.tar.gz",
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

    http_archive(
        name = "hermetic_launcher",
        sha256 = "eeb520ca97697368a4d459e06f37600550971291171a1257f02a33e17fdd2df9",
        url = "https://github.com/hermeticbuild/hermetic-launcher/releases/download/v0.0.10/hermetic_launcher-v0.0.10.tar.gz",
    )

    http_archive(
        name = "sha256.bzl",
        sha256 = "068dae10405e24f1df8912e1639c1b62cacddde0ac62bb421f72a7847caa093e",
        strip_prefix = "sha256.bzl-0.0.1",
        url = "https://github.com/hermeticbuild/sha256.star/releases/download/v0.0.1/sha256.bzl-v0.0.1.tar.gz",
    )
