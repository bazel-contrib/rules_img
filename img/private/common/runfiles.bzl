"""Resolve runfiles collisions once, after policy selection and before writing layers."""

load("@bazel_skylib//lib:paths.bzl", "paths")

def runfile_path(short_path):
    """Returns the destination of an ordinary or synthetic runfile."""
    return short_path[3:] if short_path.startswith("../") else "_main/" + short_path

def workspace_link_path(link):
    """Returns the runfiles-root-relative destination of a workspace link."""
    return paths.normalize("_main/" + link.path)

def _file_path(f):
    return runfile_path(f.short_path)

def _root_path(link):
    return link.path

# Bazel Runfiles.getRunfilesInputs overlays in this order, last writer wins
# within each depset. A policy can reorder groups and even their constituents.
_COMPONENTS = [
    ("symlinks", workspace_link_path),
    ("files", _file_path),
    ("empty_filenames", runfile_path),
    ("root_symlinks", _root_path),
]

def _target(component, entry):
    if component == "files":
        return entry
    return None if component == "empty_filenames" else entry.target_file

def _filtered(rf, drops):
    # Rebuilding with ctx.runfiles would discard synthetic empty filenames.
    result = {}
    for component, _ in _COMPONENTS:
        entries = getattr(rf, component)
        if component in drops:
            entries = depset([e for e in entries.to_list() if e not in drops[component]])
        result[component] = entries
    return struct(**result)

def resolve_runfiles(groups, default_runfiles):
    """Select a single payload per destination, retaining unchanged groups.

    Args:
        groups: Ordered runfiles objects for the selected layers.
        default_runfiles: The original binary's runfiles, before partitioning.

    Returns:
        A pair of the resolved list and the indices requiring a rebuild.
    """
    first = {}
    collisions = {}
    for i, rf in enumerate(groups):
        for component, destination in _COMPONENTS:
            for entry in getattr(rf, component).to_list():
                path = destination(entry)
                if path.startswith("/") or path in ["", ".", ".."] or path.startswith("../"):
                    fail("Invalid runfiles destination '{}'".format(path))
                claim = (i, component, entry)
                if path in first:
                    collisions.setdefault(path, [first[path]]).append(claim)
                else:
                    first[path] = claim
    if not collisions:
        return groups, {}

    winners = {}
    for component, destination in _COMPONENTS:
        for entry in getattr(default_runfiles, component).to_list() if default_runfiles != None else []:
            path = destination(entry)
            if path in collisions:
                winners[path] = _target(component, entry)

    drops = {}
    for path, claims in collisions.items():
        targets = [_target(component, entry) for _, component, entry in claims]

        # Never infer precedence from layer order. A policy can have excluded
        # the winner, or a producer may have supplied conflicting extra paths.
        if path not in winners and all([t == targets[0] for t in targets]):
            winners[path] = targets[0]
        if path not in winners or winners[path] not in targets:
            fail("Ambiguous runfiles destination '{}': cannot select Bazel's payload from {}".format(
                path,
                [t.path if t else "<empty>" for t in targets],
            ))
        keep = targets.index(winners[path])
        for j, (i, component, entry) in enumerate(claims):
            if j != keep:
                drops.setdefault(i, {}).setdefault(component, {})[entry] = True

    resolved = list(groups)
    for i, removed in drops.items():
        resolved[i] = _filtered(groups[i], removed)
    return resolved, {i: True for i in drops}
