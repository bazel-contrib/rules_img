"""Translate rules_pkg installation paths into image_layer entries."""

load("@bazel_skylib//lib:paths.bzl", "paths")
load(
    "@rules_pkg_providers//:providers.bzl",
    "PackageDirsInfo",
    "PackageFilegroupInfo",
    "PackageFilesInfo",
    "PackageSymlinkInfo",
)

MAPPING_PROVIDERS = [[PackageFilesInfo], [PackageDirsInfo], [PackageSymlinkInfo], [PackageFilegroupInfo]]

def _relative(path, origin):
    # An absolute package destination is still relative to the installation prefix.
    path = paths.normalize(path.lstrip("/"))
    if path == ".." or path.startswith("../") or "\n" in path or "\0" in path:
        fail("Invalid package path '{}' from {}".format(path, origin))
    return "" if path == "." else path

def _metadata(attrs):
    metadata = {k: attrs[k] for k in ("mode", "uid", "gid") if k in attrs}
    if "user" in attrs:
        metadata["uname"] = attrs["user"]
    if "group" in attrs:
        metadata["gname"] = attrs["group"]
    return metadata

def _add(entries, destinations, prefix, dest, value, metadata, origin):
    path = paths.join(prefix, _relative(dest, origin)).rstrip("/")
    if not path:
        fail("Cannot install '{}' from {} at the image root".format(dest, origin))

    if path in entries.origins:
        if path in destinations and destinations[path] == value and entries.metadata[path] == metadata:
            return
        fail("Conflicting mappings for /{} from {} and {}".format(path, entries.origins[path], origin))

    entries.origins[path] = origin
    destinations[path] = value

    # Even an empty attribute set reserves the destination when the layer
    # tool expands trees and places ordinary multi-output sources.
    entries.metadata[path] = metadata

def _add_mapping(entries, target, prefix):
    if PackageFilegroupInfo in target:
        # pkg_filegroup has already flattened nested groups and applied their prefixes.
        group = target[PackageFilegroupInfo]
        files = group.pkg_files
        dirs = group.pkg_dirs
        links = group.pkg_symlinks
    else:
        files = [(target[PackageFilesInfo], target.label)] if PackageFilesInfo in target else []
        dirs = [(target[PackageDirsInfo], target.label)] if PackageDirsInfo in target else []
        links = [(target[PackageSymlinkInfo], target.label)] if PackageSymlinkInfo in target else []
        if not (files or dirs or links):
            return False

    prefix = _relative(prefix, target.label)
    for info, origin in files:
        metadata = _metadata(info.attributes)
        for dest, src in info.dest_src_map.items():
            if src.is_directory and not prefix and not _relative(dest, origin):
                # REMOVE_BASE_DIRECTORY installs the children without a root entry.
                if (src, metadata) not in entries.root_trees:
                    entries.root_trees.append((src, metadata))
            else:
                _add(entries, entries.files, prefix, dest, src, metadata, origin)
    for info, origin in dirs:
        metadata = _metadata(info.attributes)
        for dest in info.dirs:
            _add(entries, entries.dirs, prefix, dest, None, metadata, origin)
    for info, origin in links:
        _add(entries, entries.symlinks, prefix, info.destination, info.target, _metadata(info.attributes), origin)
    return True

def collect_mappings(ctx):
    """Separates package mappings from ordinary image_layer sources.

    Args:
        ctx: The image_layer rule context.

    Returns:
        A pair of the collected mappings and the remaining (path, target) pairs.
    """
    entries = struct(files = {}, root_trees = [], dirs = {}, symlinks = {}, metadata = {}, origins = {})
    ordinary = []
    for target in ctx.attr.root_srcs:
        _add_mapping(entries, target, "")
    for path, target in ctx.attr.srcs.items():
        # Bazel can wrap a transitioned dictionary value in a singleton list.
        if type(target) == "list":
            target = target[0]
        if not _add_mapping(entries, target, path):
            ordinary.append((path.removeprefix("/"), target))

    if entries.origins:
        for path in ctx.attr.empty_dirs + ctx.attr.symlinks.keys():
            origin = entries.origins.get(paths.normalize(path.lstrip("/")))
            if origin:
                fail("Layer entry '{}' conflicts with mapping from {}".format(path, origin))
    return entries, ordinary
