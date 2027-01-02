"""The SBOM toolchain: an automatic referrers toolchain for rules_img.

Register one of `@rules_img_sbom//toolchains:cyclonedx` or
`@rules_img_sbom//toolchains:spdx` in your root module, or define your own with
`sbom_toolchain` to configure it.
"""

load("@rules_img//img:providers.bzl", "AutomaticReferrersToolchainInfo")

_FORMATS = {
    "cyclonedx": struct(media_type = "application/vnd.cyclonedx+json", extension = "cdx.json"),
    "spdx": struct(media_type = "application/spdx+json", extension = "spdx.json"),
}

def _base_dict(base, mode):
    if base == None:
        return None
    image = None
    if base.image != None:
        image = dict(repository = base.image.repository, registries = list(base.image.registries), digest = base.image.digest)
    sboms = []
    if mode != "ignore":
        sboms = [
            dict(path = sbom.file.path, format = sbom.format, encoding = sbom.encoding, digest = sbom.digest or "", scope = sbom.scope)
            for sbom in base.sboms
        ]
    return dict(image = image, sboms = sboms)

def _child_sbom(sbom_info, sbom_format):
    """The SBOM of a child manifest to refer to: the one in sbom_format, or any."""
    if sbom_info == None or not sbom_info.sboms:
        return None
    return sbom_info.sboms.get(sbom_format, sbom_info.sboms.values()[0])

def _generate(ctx, toolchain, request):
    """Implements AutomaticReferrersToolchainInfo.generate: writes the image's SBOMs."""
    return [_generate_format(ctx, toolchain.data, request, sbom_format, prefix = ctx.label.name) for sbom_format in toolchain.data.formats]

def _destination_dict(destination):
    return dict(
        configuration = destination.configuration.path,
        destination_file = destination.destination_file.path if destination.destination_file != None else "",
    )

def _destination_inputs(destination):
    return [destination.configuration] + ([destination.destination_file] if destination.destination_file != None else [])

def _for_destination(ctx, toolchain, request):
    """Implements AutomaticReferrersToolchainInfo.for_destination: the SBOMs pushed to one destination.

    They name the image where it is pushed: its package URL there, which a pull of it records,
    and its repository. An image manifest's SBOMs are rewritten (they are what generate wrote,
    but for the name of the image); an index's are written again, from its manifests' SBOMs
    for the same destination, so it refers to those.
    """
    data = toolchain.data
    if request.kind == "index":
        formats = {f.format: f for f in data.formats}
        return [
            _generate_format(ctx, data, request, formats[artifact.sbom_format], prefix = request.output_prefix, destination = request.destination) if getattr(artifact, "sbom_format", None) in formats else artifact
            for artifact in request.artifacts
        ]
    return [
        _set_destination(ctx, data, request, artifact) if getattr(artifact, "sbom_format", None) != None else artifact
        for artifact in request.artifacts
    ]

def _set_destination(ctx, data, request, artifact):
    content = dict(
        format = artifact.sbom_format,
        sbom = artifact.file.path,
        descriptor = request.descriptor.path,
        name = request.name,
        destination = _destination_dict(request.destination),
    )
    extension = _FORMATS[artifact.sbom_format].extension
    request_file = ctx.actions.declare_file("{}.{}.sbom_destination_request.json".format(request.output_prefix, extension))
    ctx.actions.write(request_file, json.encode(content))

    # Named like the SBOM it is made from: the name is the title of the referrer's layer.
    out = ctx.actions.declare_file("{}/{}".format(request.output_prefix, artifact.file.basename))
    ctx.actions.run(
        executable = data.tool,
        arguments = ["set-destination", "--request", request_file.path, "--out", out.path],
        inputs = [request_file, artifact.file, request.descriptor] + _destination_inputs(request.destination),
        outputs = [out],
        mnemonic = "ImageSbomDestination",
        progress_message = "Naming the image where %{{label}} pushes it in the {} SBOM of {}".format(artifact.sbom_format, request.name),
    )
    return struct(
        file = out,
        media_type = artifact.media_type,
        artifact_type = artifact.artifact_type,
        annotations = artifact.annotations,
        sbom_format = artifact.sbom_format,
    )

def _generate_format(ctx, data, request, sbom_format, *, prefix, destination = None):
    inputs = [request.descriptor]
    transitive = []
    content = dict(
        kind = request.kind,
        format = sbom_format.format,
        name = request.name,
        descriptor = request.descriptor.path,
    )

    # The workspace status is only an input when it is recorded: even without
    # --stamp, Bazel writes the current time to it.
    timestamp = dict(mode = data.timestamp, key = data.stamp_key, status_files = [])
    if data.timestamp == "stamp" and request.stamp != None:
        status_files = [request.stamp.stable_status, request.stamp.volatile_status]
        inputs.extend(status_files)
        timestamp["status_files"] = [f.path for f in status_files]
    content["timestamp"] = timestamp

    if request.kind == "manifest":
        if "package_metadata" in data.sources:
            inputs.append(request.metadata_graph)
            transitive.append(request.metadata_files)
            content["graph"] = request.metadata_graph.path
        base_mode = data.base_sbom if "base_sbom" in data.sources else "ignore"
        content["base_mode"] = base_mode
        content["base"] = _base_dict(request.base, base_mode)
        if request.base != None and base_mode != "ignore":
            inputs.extend([sbom.file for sbom in request.base.sboms])

        # Only rules_img versions with layer scanning have request.layers.
        layers = getattr(request, "layers", [])
        content["layers"] = [
            dict(scan = layer.scan.path if layer.scan != None else "", base = layer.base)
            for layer in layers
        ]
        inputs.extend([layer.scan for layer in layers if layer.scan != None])
    else:
        children = []
        for manifest in request.manifests:
            child = dict(descriptor = manifest.manifest.descriptor.path)
            inputs.append(manifest.manifest.descriptor)
            child_sbom = _child_sbom(manifest.sbom, sbom_format.format)
            if child_sbom != None:
                child["sbom"] = child_sbom.sbom.path
                child["sbom_referrer_descriptor"] = child_sbom.referrer.descriptor.path
                inputs.extend([child_sbom.sbom, child_sbom.referrer.descriptor])
            children.append(child)
        content["children"] = children
        content["index_mode"] = data.index_sbom

        # The index only refers to SBOMs that are published with it.
        content["reference_children"] = data.child_sboms == "publish"
        if destination != None:
            content["destination"] = _destination_dict(destination)
            inputs.extend(_destination_inputs(destination))

    request_file = ctx.actions.declare_file("{}.{}.sbom_request.json".format(prefix, sbom_format.extension))
    ctx.actions.write(request_file, json.encode(content))
    if destination == None:
        out = ctx.actions.declare_file("{}.{}".format(prefix, sbom_format.extension))
    else:
        # Named like the image's own SBOM: the name is the title of the referrer's layer.
        out = ctx.actions.declare_file("{}/{}.{}".format(prefix, request.label.name, sbom_format.extension))
    ctx.actions.run(
        executable = data.tool,
        arguments = ["--request", request_file.path, "--out", out.path],
        inputs = depset(inputs + [request_file], transitive = transitive),
        outputs = [out],
        mnemonic = "ImageSbom",
        progress_message = "Writing the {} SBOM of %{{label}}".format(sbom_format.format),
    )
    return struct(
        file = out,
        media_type = sbom_format.media_type,
        artifact_type = sbom_format.artifact_type,
        annotations = {},
        sbom_format = sbom_format.format,
    )

def _scan_layer(ctx, toolchain, request):
    """Implements AutomaticReferrersToolchainInfo.scan_layer: scans a layer for packages."""
    data = toolchain.data
    if request.origin == "pulled":
        mode = data.scan_pulled_layers
    else:
        mode = "best_effort" if data.scan_built_layers == "enabled" else "disabled"
    if mode == "disabled":
        return None
    if request.contents == None and mode != "required":
        return None

    content = dict(
        media_type = request.media_type or "",
        metadata = request.metadata.path if request.metadata != None else "",
    )
    inputs = [request.metadata] if request.metadata != None else []
    transitive = []
    tools = []
    if request.contents != None:
        content["contents"] = dict(tool = request.contents.executable.path, arguments = request.contents.arguments)
        transitive.append(request.contents.inputs)
        tools.append(request.contents.executable)
    else:
        # Fails if (and only if) an image needs the scan: a pulled image's layers
        # are all declared, those of platforms no image is built for too.
        content["unavailable"] = (
            "layer {} of {} must be scanned (scan_pulled_layers = \"required\"), but its blob is " +
            "not available: pull the image with its layers (layer_handling other than \"shallow\")"
        ).format(request.name, request.label)

    request_file = ctx.actions.declare_file(request.name + ".scan_request.json")
    ctx.actions.write(request_file, json.encode(content))
    out = ctx.actions.declare_file(request.name + ".scan.json")
    ctx.actions.run(
        executable = data.tool,
        arguments = ["scan-layer", "--request", request_file.path, "--out", out.path],
        inputs = depset(inputs + [request_file], transitive = transitive),
        tools = tools,
        outputs = [out],
        mnemonic = "LayerScan",
        progress_message = "Scanning a layer of %{label} for packages",
    )
    return out

_SOURCES = ["base_sbom", "layer_scan", "package_metadata"]

def _sbom_toolchain_impl(ctx):
    if not ctx.attr.formats:
        fail("formats must name at least one format")
    formats = []
    for name in ctx.attr.formats:
        if name not in _FORMATS:
            fail("unknown SBOM format {}: must be one of {}".format(repr(name), ", ".join(_FORMATS.keys())))
        if name in [f.format for f in formats]:
            fail("duplicate SBOM format " + repr(name))
        formats.append(struct(
            format = name,
            media_type = _FORMATS[name].media_type,
            extension = _FORMATS[name].extension,
            artifact_type = ctx.attr.artifact_types.get(name, _FORMATS[name].media_type),
        ))
    for name in ctx.attr.artifact_types:
        if name not in ctx.attr.formats:
            fail("artifact_types names {}, which is not in formats".format(repr(name)))
    for source in ctx.attr.sources:
        if source not in _SOURCES:
            fail("unknown SBOM source {}: must be one of {}".format(repr(source), ", ".join(_SOURCES)))
    if ctx.attr.child_sboms == "drop" and ctx.attr.index_sbom == "reference":
        fail("child_sboms = \"drop\" needs index_sbom = \"aggregate\": an index SBOM that only refers to its manifests' SBOMs is no use without them")
    return [platform_common.ToolchainInfo(
        automatic_referrers = AutomaticReferrersToolchainInfo(
            child_referrers = "drop" if ctx.attr.child_sboms == "drop" else "forward",
            generate = _generate,
            for_destination = _for_destination if ctx.attr.pushed_image_purls == "enabled" else None,
            scan_layer = _scan_layer if "layer_scan" in ctx.attr.sources else None,
            data = struct(
                formats = formats,
                sources = ctx.attr.sources,
                scan_pulled_layers = ctx.attr.scan_pulled_layers,
                scan_built_layers = ctx.attr.scan_built_layers,
                base_sbom = ctx.attr.base_sbom,
                index_sbom = ctx.attr.index_sbom,
                child_sboms = ctx.attr.child_sboms,
                timestamp = ctx.attr.timestamp,
                stamp_key = ctx.attr.stamp_key,
                tool = ctx.attr._tool[DefaultInfo].files_to_run,
            ),
        ),
    )]

sbom_toolchain = rule(
    implementation = _sbom_toolchain_impl,
    doc = """An automatic referrers toolchain that generates an SBOM for every image.

Wrap it in a `toolchain` of type `@rules_img//img:automatic_referrers_toolchain_type` and
register that in your root module:

```starlark
load("@rules_img_sbom//sbom:toolchain.bzl", "sbom_toolchain")

sbom_toolchain(
    name = "sbom_toolchain",
    formats = ["cyclonedx", "spdx"],
    base_sbom = "reference",
)

toolchain(
    name = "sbom",
    toolchain = ":sbom_toolchain",
    toolchain_type = "@rules_img//img:automatic_referrers_toolchain_type",
)
```

Every image gets one SBOM per format in `formats`, each attached as a referrer of its own.
For an image manifest, the SBOM describes the image (its primary component is the image,
identified by its manifest digest), the packages of its layers (from their
`package_metadata`), and its base image. For an image index, it lists the index's manifests,
refers to their own SBOMs (those in the same format, where they have one), and by default also
contains their components (see `index_sbom`).""",
    attrs = {
        "formats": attr.string_list(
            default = ["cyclonedx"],
            doc = """Formats of the SBOMs to generate for every image, each its own referrer:
`"cyclonedx"` (CycloneDX 1.6 JSON) and/or `"spdx"` (SPDX 3.0.1 JSON-LD).

When a base image has SBOMs in several formats, each SBOM is built from the base image SBOM in
its own format (an SBOM of the base manifest still wins over one of the index it was selected
from), so nothing is lost in conversion.""",
        ),
        "sources": attr.string_list(
            default = ["base_sbom", "package_metadata", "layer_scan"],
            doc = """What the SBOM of an image manifest is made from: any combination of (all three by default)

* **`"base_sbom"`**: the base image's SBOM (found among the referrers of a pulled base image,
  or generated for a base image built in the same build), inherited or referred to as
  `base_sbom` says.
* **`"package_metadata"`**: the Bazel package metadata (`package_metadata` targets, from
  `@package_metadata` / `@supply_chain_tools`) of what went into the image's layers.
* **`"layer_scan"`**: the packages a scan of every layer of the image (its base image's
  too) finds, with [syft](https://github.com/anchore/syft): operating system packages (the
  dpkg, rpm and apk databases), language packages (Go modules in binaries, Python, Java, npm,
  ...), binaries. See `scan_pulled_layers` and `scan_built_layers`.

A package that several sources describe is one component: components are merged by package
URL (without the qualifiers that only say where a package came from), the first source's
name and licenses winning, in the order Bazel package metadata, base SBOM, layer scan. The Go
modules that rules_go's package metadata describes and those a scan finds in the Go binaries,
or the operating system packages of a base SBOM and those of a scan of its layers, are one
component each, for example.

The image itself, and its base image, are always described.""",
        ),
        "scan_pulled_layers": attr.string(
            default = "best_effort",
            values = ["disabled", "best_effort", "required"],
            doc = """With `"layer_scan"` in `sources`: whether the layers of pulled base images are scanned.

* **`best_effort`** (default): those whose blobs are available, which a base image pulled
  with `layer_handling = "shallow"` doesn't download (its SBOM, if it has one, describes it).
* **`required`**: every one; an image whose base image's layers are not available fails to
  build.
* **`disabled`**: none: the base image's SBOM (see `sources`) describes it.

Every layer is scanned once, however many images have it.""",
        ),
        "scan_built_layers": attr.string(
            default = "enabled",
            values = ["enabled", "disabled"],
            doc = """With `"layer_scan"` in `sources`: whether the layers built by Bazel (by `image_layer`,
`layer_from_tar`, rules_pkg, ...) are scanned. Every layer is scanned once, however many images
have it.""",
        ),
        "base_sbom": attr.string(
            default = "inherit",
            values = ["inherit", "reference", "ignore"],
            doc = """How an image's SBOM incorporates the SBOM of its base image.

The base image's SBOMs are found among the referrers of a pulled base image (see `referrer_digests`
and `referrer_artifact_types` of `pull`), or is the SBOM generated for a base image built in the
same build. CycloneDX and SPDX documents are read either way, also wrapped as in-toto
attestations or sigstore bundles.

* **`inherit`** (default): copy the components (packages, the operating system, ...) and their
  dependencies into the image's SBOM, converting between formats if needed, and refer to the base
  image's SBOM. Vulnerability scanners like grype read a single document, so this lets them see the
  base image's packages.
* **`reference`**: only refer to the base image's SBOM (a CycloneDX `bom` external reference, or
  an SPDX external document reference), without copying its contents.
* **`ignore`**: leave the base image's SBOM out; the base image is still a component.""",
        ),
        "index_sbom": attr.string(
            default = "aggregate",
            values = ["aggregate", "reference"],
            doc = """What the SBOM of an image index contains, besides its manifests and references to their SBOMs.

* **`aggregate`** (default): also the components of its manifests' SBOMs (each package once,
  however many platforms ship it), with each manifest depending on its own. Scanners look up the
  SBOM of the reference they are given: for a multi-platform tag, that is the index. Trivy
  (`trivy image --sbom-sources oci`), for example, reads only the index's SBOM and doesn't follow
  references to other SBOMs, so this is what makes a multi-platform tag scannable.
* **`reference`**: nothing else. A small document, for consumers that follow the references to the
  manifests' SBOMs: each manifest with its digest and a `bom` reference to its SBOM (by serial
  number and SHA-256), and no dependency graph (in CycloneDX; SPDX keeps the relationships that
  connect its packages).""",
        ),
        "child_sboms": attr.string(
            default = "publish",
            values = ["publish", "drop"],
            doc = """Whether the manifests of an image index publish their own SBOMs along with the index.

Either way, every manifest of the index gets its SBOMs generated (an `aggregate` index SBOM is built
from them), and a manifest pushed by itself still pushes its own.

* **`publish`** (default): pushing the index pushes the SBOMs of its manifests too, each a referrer of
  its manifest, and the index's `sbom` output group has them. The index's SBOM refers to them.
* **`drop`**: only the index's SBOMs are published with it, and the index's SBOM doesn't refer to its
  manifests' (they aren't published). Scanners given a platform manifest's digest then find no SBOM
  of its own. Needs `index_sbom = "aggregate"`, so the index's SBOM has the manifests' packages.""",
        ),
        "timestamp": attr.string(
            default = "none",
            values = ["none", "stamp", "now"],
            doc = """Whether, and which, creation time the SBOMs record.

* **`none`** (default): none, so an unchanged image always gets the same SBOM, byte for byte, and
  with it the same referrer digest (and signature). CycloneDX leaves out its (optional) timestamp;
  SPDX requires a creation time, and gets the Unix epoch.
* **`stamp`**: the value of `stamp_key` in Bazel's workspace status, for images that are stamped:
  as the image's `stamp` attribute, `--@rules_img//img/settings:stamp` and `--stamp` decide, like
  the image's own stamped values. Unstamped images record none. A key of the stable status (one
  starting with `STABLE_`, such as a commit time) keeps stamped SBOMs reproducible too.
* **`now`**: the time the SBOM was generated. Not reproducible: the SBOM (and its referrer digest)
  differs whenever it is generated again, but a cached SBOM keeps the time it was generated at.""",
        ),
        "stamp_key": attr.string(
            default = "BUILD_TIMESTAMP",
            doc = """The workspace status key recorded as the creation time with `timestamp = "stamp"`.

Its value is either Unix seconds (like `BUILD_TIMESTAMP`) or an RFC 3339 time. Looked up in the
stable status first, then in the volatile status. A stamped image fails to build if the key is
missing.""",
        ),
        "pushed_image_purls": attr.string(
            default = "enabled",
            values = ["enabled", "disabled"],
            doc = """Whether the SBOMs pushed with an image name it where it is pushed.

Where an image will be pushed isn't known when its SBOM is built, so the SBOM names the image by
its label and digest, without a package URL (every package URL type for images needs a
repository). With `enabled` (the default), the SBOMs that a push of the image to a known
registry and repository pushes (each of the image's `push_specs`, and each `image_push` of it)
name it there instead: the image's primary component gets the package URL a pull of it records,
`pkg:docker/<repository>@<digest>?repository_url=<registry>` (also as its reference, as a
pulled image has), and the repository in place of the label in its name; the document gets a
serial number (or SPDX namespace) of its own. For an image index, so do its manifests, in their
own SBOMs and in the index's, which refers to the SBOMs pushed with them. Each destination gets
SBOMs of its own, and the `sbom` output group of the pushing target (an `image_push`, or an image
with `push_specs`) has those it pushes.

The SBOM is rewritten, not built again, so this is cheap, even for many destinations. A
`bazel run` of the push that overrides the registry or repository (`--registry`, `--repository`)
pushes SBOMs that name the destination they were built for.

With `disabled`, every push pushes the same SBOMs, whatever its destination, and the `sbom`
output group has those.""",
        ),
        "artifact_types": attr.string_dict(
            doc = """Artifact type of the SBOM referrers, per format. A format defaults to its media type
(`application/vnd.cyclonedx+json` or `application/spdx+json`), which is what most tools look for.
For example, `{"cyclonedx": "sbom/cyclone-dx"}` follows the Notary Project's convention (as
Kyverno's examples do).""",
        ),
        "_tool": attr.label(
            default = Label("//:img-sbom"),
            executable = True,
            cfg = "exec",
        ),
    },
)
