"""Platform spec parsing and selection of image index children.

Both a requested spec and a candidate platform are normalized before they are compared,
mirroring containerd. Only base selection and variant merging use compatibility
fallbacks. Filtering downloads by `linux/amd64` must never fetch `linux/386`.

A spec that spells out no variant (`linux/arm64`) matches every variant of that
OS/architecture; one that does (`linux/arm64/v9`) matches only that variant. That keeps a
single invariant: adding a filter never changes which child `select_base` picks for a
given target platform, it only drops platforms that were not asked for. Comparing a bare
`os/architecture` strictly would silently downgrade a build whose target platform asks for
a variant, and where the fallback vector does not end at the variant-less entry
(`linux/arm`) it would break the build outright.
"""

load("//img/private:manifest_media_type.bzl", "kind")

def _normalize_os(os):
    os = os.lower()
    if os == "macos":
        return "darwin"
    return os

def _normalize_arch(architecture, variant):
    """Normalize an architecture/variant pair.

    Mirrors containerd's normalizeArch:
    https://github.com/containerd/platforms/blob/v1.0.0-rc.5/database.go#L76

    Args:
        architecture: The architecture, as found in an OCI platform object.
        variant: The variant, as found in an OCI platform object (may be empty).

    Returns:
        Tuple of the normalized (architecture, variant).
    """
    architecture = architecture.lower()
    variant = variant.lower()
    if architecture == "i386":
        return ("386", "")
    if architecture in ["x86_64", "x86-64", "amd64"]:
        if variant == "v1":
            variant = ""
        return ("amd64", variant)
    if architecture in ["aarch64", "arm64"]:
        if variant in ["8", "v8", "v8.0"]:
            variant = ""
        elif variant in ["9", "9.0", "v9.0"]:
            variant = "v9"
        return ("arm64", variant)
    if architecture == "armhf":
        return ("arm", "v7")
    if architecture == "armel":
        return ("arm", "v6")
    if architecture == "arm":
        if variant in ["", "7"]:
            variant = "v7"
        elif variant in ["5", "6", "8"]:
            variant = "v" + variant
        return ("arm", variant)
    return (architecture, variant)

# In ascending order within each family. Match containerd/platforms v1.0.0-rc.5
# (compare.go) and the variants supported by //img/constraints.
_AMD64 = ["", "v1", "v2", "v3", "v4"]
_ARM = ["v5", "v6", "", "v7", "v8"]
_ARM64_V8 = ["v8"] + ["v8.{}".format(i) for i in range(1, 10)]
_ARM64_V9 = ["v9"] + ["v9.{}".format(i) for i in range(1, 8)]

def compatible_variants(architecture, variant):
    """Find the base variants supported by a target.

    Args:
        architecture: Target CPU architecture.
        variant: Target variant from the Bazel platform constraints.

    Returns:
        Compatible variants for the same architecture, most specific first.
    """

    # Prefer the exact spelling over its equivalent baseline. An empty
    # variant means v1 on amd64 and v7 on 32-bit ARM.
    if architecture == "amd64" and not variant:
        return ["", "v1"]
    if architecture == "arm" and not variant:
        return ["", "v7", "v6", "v5"]
    if architecture == "amd64" and variant in _AMD64:
        return reversed(_AMD64[:_AMD64.index(variant) + 1])
    if architecture == "arm" and variant in _ARM:
        return reversed(_ARM[:_ARM.index(variant) + 1])
    if architecture == "arm64":
        if variant in _ARM64_V8:
            return reversed(_ARM64_V8[:_ARM64_V8.index(variant) + 1])
        if variant in _ARM64_V9:
            # v9.x supports v9.0 through v9.x and v8.0 through v8.(5+x).
            minor = _ARM64_V9.index(variant)
            return reversed(_ARM64_V9[:minor + 1]) + reversed(_ARM64_V8[:minor + 6])
    return [variant]

def select_base_manifest(manifests, os, architecture, variant):
    """Pick the best compatible child without changing its variant spelling.

    Args:
        manifests: ImageManifestInfo providers from the base index.
        os: Target operating system.
        architecture: Target CPU architecture.
        variant: Target variant from the Bazel platform constraints.

    Returns:
        The selected manifest, or None if no child is compatible.
    """
    exact = {}
    normalized = {}
    for manifest in manifests:
        if manifest.os == os and manifest.architecture == architecture:
            if manifest.variant == variant:
                return manifest
            exact.setdefault(manifest.variant, manifest)
            normalized.setdefault(_normalize_arch(architecture, manifest.variant), manifest)

    # At each compatibility level prefer an exact spelling, then an alias
    # (e.g. arm64/v9.0 for v9), before considering a lower variant.
    _, variant = _normalize_arch(architecture, variant)
    for candidate in compatible_variants(architecture, variant):
        if candidate in exact:
            return exact[candidate]
        key = _normalize_arch(architecture, candidate)
        if key in normalized:
            return normalized[key]
    return None

def merged_variant(architecture, base, target):
    """Resolve the variant during analysis, mirroring metadata.MergedVariant in img.

    Args:
        architecture: CPU architecture shared by the base and target.
        base: Variant declared by the base image, if any.
        target: Target variant from the Bazel platform constraints.

    Returns:
        The lowest known variant supporting both inputs, or the explicit base
        variant when compatibility is unknown.
    """
    if not base or base == target:
        return target
    if architecture == "arm" and not target:
        target = "v7"
    if not target:
        return base

    _, base_variant = _normalize_arch(architecture, base)
    if architecture == "arm64" and not base_variant:
        base_variant = "v8"
    if base_variant in compatible_variants(architecture, target):
        return target

    # Two arm64 variants can be incomparable, e.g. v8.6 and v9. Pick the
    # first known variant supporting both. Preserve an unknown base verbatim.
    if architecture == "arm64" and target not in compatible_variants(architecture, base_variant):
        for candidate in _ARM64_V9:
            supported = compatible_variants(architecture, candidate)
            if base_variant in supported and target in supported:
                return candidate
    return base

def _normalize_platform(os, architecture, variant):
    (architecture, variant) = _normalize_arch(architecture, variant)
    return struct(
        os = _normalize_os(os),
        architecture = architecture,
        variant = variant,
    )

def parse_platform_spec(spec):
    """Parse a platform spec of the form "os/architecture[/variant]".

    Unlike containerd's parser, this rejects shorthands that would be completed from the
    host platform ("amd64", "linux"): a repository rule must not depend on the host.

    Args:
        spec: The platform spec string.

    Returns:
        struct with the spec as written, its normalized os, architecture and variant, and
        any_variant telling whether the spec left the variant open.
    """
    parts = spec.split("/")
    if len(parts) < 2 or len(parts) > 3 or not all([len(part) > 0 for part in parts]):
        fail("""invalid platform "{}": expected "os/architecture" or "os/architecture/variant" (e.g. "linux/amd64")""".format(spec))
    normalized = _normalize_platform(parts[0], parts[1], parts[2] if len(parts) == 3 else "")
    return struct(
        spec = spec,
        os = normalized.os,
        architecture = normalized.architecture,
        variant = normalized.variant,
        any_variant = len(parts) == 2,
    )

def matching_spec_indices(platform, specs):
    """Find the specs an OCI platform object matches.

    Args:
        platform: The "platform" object of an index entry (dict, may be empty).
        specs: List of structs as returned by parse_platform_spec.

    Returns:
        List of indices into specs that the platform matches (empty if none do).
    """
    os = platform.get("os", "")
    architecture = platform.get("architecture", "")
    if not os or not architecture:
        # An entry without a platform cannot be selected by a filter.
        return []
    candidate = _normalize_platform(os, architecture, platform.get("variant", ""))
    return [
        index
        for (index, spec) in enumerate(specs)
        if (candidate.os == spec.os and
            candidate.architecture == spec.architecture and
            (spec.any_variant or candidate.variant == spec.variant))
    ]

def format_platform(platform):
    """Format an OCI platform object for error messages.

    Args:
        platform: The "platform" object of an index entry (dict, may be empty).

    Returns:
        A string of the form "os/architecture[/variant]", or "<no platform>" if the entry
        carries no platform information.
    """
    os = platform.get("os", "")
    architecture = platform.get("architecture", "")
    if not os or not architecture:
        return "<no platform>"
    variant = platform.get("variant", "")
    if variant:
        return "{}/{}/{}".format(os, architecture, variant)
    return "{}/{}".format(os, architecture)

def select_index_children(children, specs):
    """Decide what to do with every child descriptor of an image index.

    The whole index is triaged before anything is downloaded, so a spec that matches
    nothing is reported without having spent a single request on the specs that did match.

    Args:
        children: The "manifests" list of an index blob.
        specs: List of structs as returned by parse_platform_spec. An empty list selects
            every child, which is what an unfiltered pull does.

    Returns:
        struct with
            selected: descriptors whose manifest and config are to be downloaded.
            omitted: digests of children that are deliberately not downloaded, either
                because a spec rejected them or because they are not image manifests.
            nested: digests of selected children that are indexes themselves.
            unmatched: specs, as written, that no child matched.
            available: the formatted platform of every child, deduplicated.
    """
    selected = []
    omitted = []
    nested = []
    available = []
    matched = [False] * len(specs)
    for child in children:
        platform = child.get("platform", {})
        formatted = format_platform(platform)
        if formatted not in available:
            available.append(formatted)
        if len(specs) > 0:
            matching = matching_spec_indices(platform, specs)
            if len(matching) == 0:
                omitted.append(child["digest"])
                continue
            for index in matching:
                matched[index] = True
        child_kind = kind(child.get("mediaType"))
        if child_kind == "index":
            nested.append(child["digest"])
        elif child_kind == "manifest":
            selected.append(child)
        else:
            # Not an image manifest at all (an OCI artifact, say). These were never
            # downloaded, so image_import has to skip them too.
            omitted.append(child["digest"])
    return struct(
        selected = selected,
        omitted = omitted,
        nested = nested,
        unmatched = [spec.spec for (index, spec) in enumerate(specs) if not matched[index]],
        available = available,
    )
