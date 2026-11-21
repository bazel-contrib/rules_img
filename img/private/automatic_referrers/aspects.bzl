"""Aspects that collect the inputs of automatic referrers (SBOMs).

Both are always attached by the image rules, but return at once unless an
automatic referrers toolchain is registered: an aspect's propagation is decided
before toolchains are resolved, so it can't be skipped altogether.
"""

load("@bazel_features//:features.bzl", "bazel_features")
load("@package_metadata//:defs.bzl", "PackageAttributeInfo", "PackageMetadataInfo")
load("@package_metadata//licenses/providers:license_kind_info.bzl", "LicenseKindInfo")
load("//img/private/providers:automatic_referrers_info.bzl", "BaseSbomInfo", "ImageSbomInfo")
load("//img/private/providers:index_info.bzl", "ImageIndexInfo")
load("//img/private/providers:pull_info.bzl", "PullInfo")
load("//img/private/providers:pulled_referrers_info.bzl", "PulledReferrersInfo")
load("//img/private/supply_chain_tools/gather_metadata:core.bzl", "gather_metadata_info_common", "should_traverse")
load("//img/private/supply_chain_tools/gather_metadata:providers.bzl", "TransitiveMetadataInfo", "null_transitive_metadata_info")

AUTOMATIC_REFERRERS_TOOLCHAIN = str(Label("//img:automatic_referrers_toolchain_type"))

OPTIONAL_AUTOMATIC_REFERRERS_TOOLCHAIN = config_common.toolchain_type(AUTOMATIC_REFERRERS_TOOLCHAIN, mandatory = False)

def automatic_referrers_toolchain(ctx):
    """Return the AutomaticReferrersToolchainInfo of the registered toolchain, or None.

    Args:
        ctx: Rule or aspect context that declares OPTIONAL_AUTOMATIC_REFERRERS_TOOLCHAIN.

    Returns:
        AutomaticReferrersToolchainInfo or None.
    """
    toolchain = ctx.toolchains[AUTOMATIC_REFERRERS_TOOLCHAIN]
    if toolchain == None:
        return None
    return toolchain.automatic_referrers

def _metadata_aspect_impl(target, ctx):
    if ctx.toolchains[AUTOMATIC_REFERRERS_TOOLCHAIN] == None:
        return [null_transitive_metadata_info]

    # The implementation of @supply_chain_tools//gather_metadata:gather_metadata.bzl%gather_metadata_info.
    return gather_metadata_info_common(
        target,
        ctx,
        want_providers = [PackageAttributeInfo, PackageMetadataInfo, LicenseKindInfo],
        provider_factory = TransitiveMetadataInfo,
        null_provider_instance = null_transitive_metadata_info,
        filter_func = should_traverse,
        enable_intermediate_pruning = False,
    )

def _metadata_propagation(ctx):
    # Only follow the edges gather_metadata_info_common would traverse anyway, so
    # the aspect isn't evaluated for the targets behind them at all.
    kind = struct(rule = struct(kind = ctx.rule.qualified_kind.rule_name))
    return [name for name in dir(ctx.rule.attr) if should_traverse(kind, name)]

metadata_aspect = aspect(
    doc = """Collects package metadata of an image's layers into TransitiveMetadataInfo.

Like `@supply_chain_tools//gather_metadata:gather_metadata.bzl%gather_metadata_info`,
but a no-op without an automatic referrers toolchain.""",
    implementation = _metadata_aspect_impl,
    attr_aspects = _metadata_propagation if bazel_features.rules.aspect_propagation_context else ["*"],
    provides = [TransitiveMetadataInfo],
    apply_to_generating_rules = True,
    toolchains = [OPTIONAL_AUTOMATIC_REFERRERS_TOOLCHAIN],
)

_NO_BASE_SBOM = BaseSbomInfo(image_sbom = None, referrers = None, index_info = None, pull_info = None, position = None, children = None)

def _built_on_child(target, info):
    """BaseSbomInfo for an image without an SBOM, built on the base that info describes.

    If that base is an index, the image was built on one of its children: the one
    whose layers its own start with (the one its base selection chose). Selecting it
    here keeps the SBOM of that child for an image built on this one, whose own base
    (this image) isn't a child of the index.
    """
    if info.index_info == None or info.position != None or ImageManifestInfo not in target:
        return info
    image = target[ImageManifestInfo]
    layers = [layer.metadata for layer in image.layers]
    platform = (image.os, image.architecture, getattr(image, "variant", None) or "")
    position = None
    best = None
    for (i, manifest) in enumerate(info.index_info.manifests):
        base_layers = [layer.metadata for layer in manifest.layers]
        if len(base_layers) > len(layers) or layers[:len(base_layers)] != base_layers:
            continue

        # The most layers in common; between children with the same layers (none,
        # say), the one of the image's platform.
        same_platform = 1 if platform == (manifest.os, manifest.architecture, getattr(manifest, "variant", None) or "") else 0
        rank = (len(base_layers), same_platform)
        if best == None or rank > best:
            best, position = rank, i
    if position == None:
        return info
    return BaseSbomInfo(
        image_sbom = info.image_sbom,
        referrers = info.referrers,
        index_info = info.index_info,
        pull_info = info.pull_info,
        position = position,
        children = info.children,
    )

def _base_sbom_aspect_impl(target, ctx):
    if ctx.toolchains[AUTOMATIC_REFERRERS_TOOLCHAIN] == None:
        return [_NO_BASE_SBOM]

    # A base built in this build with an SBOM: it already describes its own base.
    # The children of an index have their own: for a child without an SBOM, that
    # of its base.
    if ImageSbomInfo in target:
        children = None
        if ImageIndexInfo in target:
            manifests = getattr(ctx.rule.attr, "manifests", None) or []
            if type(manifests) == "list" and len(manifests) == len(target[ImageIndexInfo].manifests):
                children = [m[BaseSbomInfo] if BaseSbomInfo in m else None for m in manifests]
        return [BaseSbomInfo(
            image_sbom = target[ImageSbomInfo],
            referrers = None,
            index_info = target[ImageIndexInfo] if ImageIndexInfo in target else None,
            pull_info = None,
            position = None,
            children = children,
        )]

    # A pulled base: its SBOMs are among its referrers.
    if PulledReferrersInfo in target:
        return [BaseSbomInfo(
            image_sbom = None,
            referrers = target[PulledReferrersInfo],
            index_info = target[ImageIndexInfo] if ImageIndexInfo in target else None,
            pull_info = target[PullInfo] if PullInfo in target else None,
            position = None,
            children = None,
        )]

    # A built index without an SBOM of its own (automatic referrers disabled): its
    # children have theirs, or their bases do.
    if ImageIndexInfo in target:
        manifests = getattr(ctx.rule.attr, "manifests", None) or []
        if type(manifests) == "list" and len(manifests) == len(target[ImageIndexInfo].manifests):
            return [BaseSbomInfo(
                image_sbom = None,
                referrers = None,
                index_info = target[ImageIndexInfo],
                pull_info = None,
                position = None,
                children = [m[BaseSbomInfo] if BaseSbomInfo in m else None for m in manifests],
            )]

    # Anything else (a base built without an SBOM, ...): keep walking up its base.
    base = getattr(ctx.rule.attr, "base", None)
    if type(base) == "Target" and BaseSbomInfo in base:
        return [_built_on_child(target, base[BaseSbomInfo])]
    return [_NO_BASE_SBOM]

base_sbom_aspect = aspect(
    doc = "Walks up `base` to the nearest image with an SBOM: a built image's ImageSbomInfo, or a pulled image's referrers.",
    implementation = _base_sbom_aspect_impl,
    attr_aspects = ["base", "manifests"],
    provides = [BaseSbomInfo],
    toolchains = [OPTIONAL_AUTOMATIC_REFERRERS_TOOLCHAIN],
)
