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

def _ordered(entries, component, destination):
    if not entries:
        return []
    items = entries.to_list()
    if len(items) < 2:
        return items

    # Only reorder independent destinations. Tree artifacts expand at execution
    # time, and whiteouts and link traversal may depend on insertion order.
    by_path = {}
    for entry in items:
        path = destination(entry)
        f = _target(component, entry)
        if path in by_path or path.startswith(".wh.") or "/.wh." in path:
            return items
        if f and (f.is_directory or getattr(f, "is_symlink", False)):
            return items
        by_path[path] = entry
    return [by_path[path] for path in sorted(by_path)]

def ordered_runfiles(rf):
    """Order entries within each group component for stable archive generation.

    Keep the original depsets for winner selection and action inputs. Candidates
    built by the aspect are reusable only if resolution did not change the group.
    The archiver chooses hardlink targets as it writes, after this ordering.

    Args:
        rf: Runfiles of one group.

    Returns:
        A struct of lists with the same components as rf.
    """
    return struct(**{
        component: _ordered(getattr(rf, component), component, destination)
        for component, destination in _COMPONENTS
    })

def _filtered(rf, drops):
    # Rebuilding with ctx.runfiles would discard synthetic empty filenames.
    result = {}
    for component, _ in _COMPONENTS:
        entries = getattr(rf, component)
        if component in drops:
            entries = depset([e for e in entries.to_list() if e not in drops[component]])
        result[component] = entries
    return struct(**result)

def resolve_runfiles(groups, default_runfiles, collect_top_level = False):
    """Select a single payload per destination, retaining unchanged groups.

    Args:
        groups: Ordered runfiles objects for the selected layers.
        default_runfiles: The original binary's runfiles, before partitioning.
        collect_top_level: Collect the forwarding links for shared placement.

    Returns:
        The resolved groups, indices requiring a rebuild and sorted forwarding names.
    """

    # A native supplier (e.g. Python's legacy package initializers) runs
    # again on a policy merge. A subset can synthesize an empty source file
    # that the complete tree suppressed with a bytecode-only initializer.
    # Never add back files a policy excluded. Only prune invented empties.
    allowed_empty = {p: True for p in default_runfiles.empty_filenames.to_list()} if default_runfiles != None else None
    drops = {}
    first = {}
    collisions = {}
    for i, rf in enumerate(groups):
        for component, destination in _COMPONENTS:
            for entry in getattr(rf, component).to_list():
                path = destination(entry)
                if path.startswith("/") or path in ["", ".", ".."] or path.startswith("../"):
                    fail("Invalid runfiles destination '{}'".format(path))
                if component == "empty_filenames" and allowed_empty != None and entry not in allowed_empty:
                    drops.setdefault(i, {}).setdefault(component, {})[entry] = True
                    continue
                claim = (i, component, entry)
                if path in first:
                    collisions.setdefault(path, [first[path]]).append(claim)
                else:
                    first[path] = claim

    # Collision resolution always keeps one claim. Use the same destinations
    # for forwarding so the launcher does not depend on depset order either.
    top_level = []
    if collect_top_level:
        names = {path.split("/", 1)[0]: True for path in first}
        names.pop("_repo_mapping", None)  # Placed separately next to the launcher.
        top_level = sorted(names)
    if not collisions and not drops:
        return groups, {}, top_level

    winners = {}
    for component, destination in _COMPONENTS:
        for entry in getattr(default_runfiles, component).to_list() if collisions and default_runfiles != None else []:
            path = destination(entry)
            if path in collisions:
                winners[path] = _target(component, entry)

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
    return resolved, {i: True for i in drops}, top_level
