"""Package metadata overrides for dependencies used by image layers."""

load("@package_metadata//:defs.bzl", "PackageMetadataInfo", "PackageMetadataOverrideInfo")

def _package_metadata_override_impl(ctx):
    targets = {label: True for label in ctx.attr.targets}
    return [PackageMetadataOverrideInfo(
        packages = struct(contains = lambda label: str(label) in targets),
        metadata = ctx.attr.metadata[PackageMetadataInfo],
    )]

_package_metadata_override = rule(
    implementation = _package_metadata_override_impl,
    attrs = {
        "metadata": attr.label(mandatory = True, providers = [PackageMetadataInfo]),
        "targets": attr.string_list(mandatory = True),
    },
)

def package_metadata_override(name, targets, metadata, **kwargs):
    """Supply or replace package metadata for the named targets in image SBOMs.

    Pass this rule to the overrides of a package_metadata_toolchain registered
    for @rules_img//img:package_metadata_toolchain_type.

    Args:
        name: Name of the override.
        targets: Exact target labels, resolved in the calling package.
        metadata: A package_metadata target.
        **kwargs: Common rule attributes.
    """

    # Resolve labels without making the overridden targets dependencies of
    # their own metadata toolchain.
    _package_metadata_override(
        name = name,
        targets = [str(native.package_relative_label(target)) for target in targets],
        metadata = metadata,
        **kwargs
    )
