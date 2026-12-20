"""Binary layer rule for packaging a *_binary target into a container image layer."""

load("@bazel_skylib//lib:paths.bzl", "paths")
load("@bazel_skylib//rules:common_settings.bzl", "BuildSettingInfo")
load("@hash63.bzl", "hash63")
load("@rules_runfiles_group//runfiles_group:packager.bzl", "packager")
load(
    "//img/private:runfiles_group_layers.bzl",
    "RUNFILES_GROUP_LAYERS_OPS",
    "RulesImgRunfilesGroupsInfo",
    "group_layer_args",
    "layer_reuse_key",
    "normalize_path",
    "runfiles_group_layers_aspect",
    "thaw_layer",
)
load("//img/private/common:build.bzl", "TOOLCHAINS")
load("//img/private/common:layer_attrs.bzl", "layer_attrs")
load("//img/private/common:runfiles.bzl", "resolve_runfiles")
load(
    "//img/private/common:tar_layer.bzl",
    "DEDUP_BY_CONTENT_END",
    "DEDUP_BY_CONTENT_START",
    "create_single_layer",
    "create_tar_layer",
    "empty_runfile_short_path",
    "file_type",
    "files_arg",
    "get_repo_mapping_manifest",
    "place_extra_executable_files",
    "resolve_layer_settings",
    "root_symlinks_arg",
    "symlinks_arg",
    "to_short_path_pair",
)
load("//img/private/common:transitions.bzl", "reset_compact_image_transition")
load("//img/private/providers:layer_config_info.bzl", "ImageLayerConfigInfo")
load("//img/private/providers:layers_info.bzl", "LayersInfo")

_BinaryRunInfo = provider(
    doc = """\
This provider is only used by a private aspect and shouldn't be visible outside the layer_from_binary rule.
Collects args and env of a *_binary target.
""",
    fields = dict(
        args = "Arguments of the *_binary target",
        env = "Environment variables of the *_binary target",
    ),
)

def _binary_run_info_extraction_aspect_impl(target, ctx):
    # https://bazel.build/reference/be/common-definitions#common-attributes-binaries
    # Find "args" attribute (list of strings)
    # Find RunEnvironmentInfo or "env" attribute (string -> string dict)
    extracted_args = []
    extracted_env = {}

    targets_for_expansion = [target]
    if hasattr(ctx.rule.attr, "data") and type(ctx.rule.attr.data) == type([]):
        # Collect data for expansion
        targets_for_expansion.extend(ctx.rule.attr.data)
    if hasattr(ctx.rule.attr, "args"):
        if type(ctx.rule.attr.args) != type([]):
            fail("Expected args to be a list, got", type(ctx.rule.attr.args))
        for arg in ctx.rule.attr.args:
            arg = ctx.expand_location(arg, targets = targets_for_expansion)
            arg = ctx.expand_make_variables("args", arg, {})
            extracted_args.extend(ctx.tokenize(arg))
    if RunEnvironmentInfo in target:
        env_info = target[RunEnvironmentInfo]
        extracted_env.update(env_info.environment)
    elif hasattr(ctx.rule.attr, "env"):
        env_attr = ctx.rule.attr.env
        if type(ctx.rule.attr.env) != type({}):
            fail("Expected env to be a dict, got", type(env_attr))
        for k, v in env_attr.items():
            v = ctx.expand_location(v, targets = targets_for_expansion)
            v = ctx.expand_make_variables("env", v, {})
            extracted_env[k] = v

    return [
        _BinaryRunInfo(
            args = extracted_args,
            env = extracted_env,
        ),
    ]

_binary_run_info_extraction_aspect = aspect(
    implementation = _binary_run_info_extraction_aspect_impl,
    attr_aspects = [],  # The aspect only inspect the target itself (not the deps)
    provides = [_BinaryRunInfo],
)

def _binary(ctx):
    """The binary target. Bazel passes the target of an attribute with a transition as a list of one."""
    binary = ctx.attr.binary
    return binary[0] if type(binary) == "list" else binary

_normalize_path = normalize_path

def _resolve_runfiles_config(ctx, path_in_image, has_runfiles_groups):
    """Resolve runfiles placement configuration."""
    mode = ctx.attr.runfiles_sharing_mode
    if mode == "auto":
        mode = ctx.attr._default_runfiles_sharing_mode[BuildSettingInfo].value
    if mode == "auto":
        mode = "shared" if has_runfiles_groups else "private"

    conventional_runfiles_path = ctx.attr.runfiles_path if ctx.attr.runfiles_path else "{}.runfiles".format(path_in_image)

    if mode == "shared":
        if ctx.attr.runfiles_shared_path:
            content_path = ctx.attr.runfiles_shared_path
        else:
            content_path = ctx.attr._default_runfiles_shared_path[BuildSettingInfo].value
        return struct(
            shared = True,
            forward = paths.normalize(_normalize_path(conventional_runfiles_path)) != paths.normalize(_normalize_path(content_path)),
            runfiles_content_path = content_path,
            runfiles_symlink_path = conventional_runfiles_path,
        )
    else:
        return struct(
            shared = False,
            forward = False,
            runfiles_content_path = conventional_runfiles_path,
            runfiles_symlink_path = None,
        )

def _default_metadata_args(ctx):
    """The --default-metadata flag, as image_layer passes it.

    A fresh list per call because each layer builds its own argument list.
    """
    if not ctx.attr.default_metadata:
        return []
    return ["--default-metadata", ctx.attr.default_metadata]

def _append_extra_default_files(ctx, default_files, exe, path_in_image, extra_args, extra_inputs):
    """Append additional default outputs (beyond the executable) as tar entries.

    Files are placed relative to the executable (anchored at path_in_image),
    using the shared place_extra_executable_files helper. The depset is streamed
    lazily and never flattened in Starlark.
    """
    place_extra_executable_files(ctx, default_files, exe, _normalize_path(path_in_image), extra_args, extra_inputs)

def _append_shared_runfiles_symlink_args(ctx, runfiles_config, content_prefix, top_level, extra_args):
    """Forward each resolved top-level entry once, in stable order."""

    # A shared tree at its own visible path needs no forwarding links.
    if not runfiles_config.forward:
        return
    symlink_prefix = _normalize_path(runfiles_config.runfiles_symlink_path)
    rel_content = "/".join([".."] * (symlink_prefix.count("/") + 1)) + "/" + content_prefix
    pair_format = "{}\0{}\0%s".format(symlink_prefix, rel_content)
    symlink_args = ctx.actions.args()
    symlink_args.set_param_file_format("multiline")
    symlink_args.use_param_file("--symlink-pairs-from-file=%s", use_always = True)
    symlink_args.add_all(top_level, format_each = pair_format)
    extra_args.append(symlink_args)

def _append_binary_args(ctx, exe, path_in_image, top_level, runfiles_config, content_prefix, extra_args, extra_inputs, default_files):
    """Append binary executable, symlinks, and repo mapping args to a layer."""
    binary_args = ctx.actions.args()
    binary_args.set_param_file_format("multiline")
    binary_args.use_param_file("--add-from-file=%s", use_always = True)
    binary_args.add_all([exe], map_each = files_arg, format_each = "{}\0%s".format(_normalize_path(path_in_image)), expand_directories = False)
    extra_args.append(binary_args)

    _append_shared_runfiles_symlink_args(ctx, runfiles_config, content_prefix, top_level, extra_args)

    repo_mapping_manifest = get_repo_mapping_manifest(_binary(ctx))
    if repo_mapping_manifest != None:
        extra_inputs.append(depset([repo_mapping_manifest]))
        repo_mapping_args = ctx.actions.args()
        repo_mapping_args.set_param_file_format("multiline")
        repo_mapping_args.use_param_file("--add-from-file=%s", use_always = True)
        repo_mapping_args.add_all([repo_mapping_manifest], map_each = files_arg, format_each = "{}.repo_mapping\0%s".format(_normalize_path(path_in_image)), expand_directories = False)
        repo_mapping_args.add(DEDUP_BY_CONTENT_START)
        repo_mapping_args.add_all([repo_mapping_manifest], map_each = files_arg, format_each = "{}/_repo_mapping\0%s".format(
            _normalize_path(runfiles_config.runfiles_symlink_path) if runfiles_config.shared else content_prefix,
        ), expand_directories = False)
        repo_mapping_args.add(DEDUP_BY_CONTENT_END)
        extra_args.append(repo_mapping_args)

    _append_extra_default_files(ctx, default_files, exe, path_in_image, extra_args, extra_inputs)

def _create_grouped_layers(ctx, settings, exe, path_in_image, ordered_groups, runfiles_config, executable_group_index, reuse_key):
    """Create multiple layers from the binary's runfiles groups.

    Each runfiles group becomes its own layer. The binary executable, the links
    that rebuild the runfiles tree in shared mode, and the repo-mapping manifest
    go into the final output reserved for the executable by the planner.

    A group whose layer runfiles_group_layers_aspect already built, with the same
    settings this target would use (reuse_key), takes that layer as it is. Every
    other group's layer is built here, from the group's content.
    """
    all_layers = []
    group_indices = []
    all_outs = []
    all_metadata = []
    all_compact_streams = []
    all_mtrees = []
    all_ztocs = []
    default_info = _binary(ctx)[DefaultInfo]
    content_prefix = _normalize_path(runfiles_config.runfiles_content_path)

    # Every group's contents as a runfiles object, resolved once and shared by the
    # per-group layers and the binary layer. A group whose content is a bare depset
    # of File (the files-only form) is lifted here, yielding empty
    # symlink/root_symlink/empty_filename depsets, so both content forms are placed
    # by the same code below.
    all_group_runfiles = [packager.runfiles(ctx, group.handle.content) for group in ordered_groups]

    all_group_runfiles, changed, top_level = resolve_runfiles(all_group_runfiles, default_info.default_runfiles, runfiles_config.forward)

    for i in range(len(ordered_groups)):
        rf = all_group_runfiles[i]
        if i != executable_group_index and not (rf.files or rf.symlinks or rf.root_symlinks or rf.empty_filenames):
            continue
        layer_name = "{}_{}".format(ctx.attr.name, i)
        handle = ordered_groups[i].handle

        # The executable group's layer also carries the binary, so it is never the
        # aspect's layer.
        if i != executable_group_index and i not in changed and reuse_key != None and handle.layer != None and handle.key == reuse_key:
            created = thaw_layer(handle.layer)
        else:
            extra_args, extra_inputs = group_layer_args(ctx, rf, content_prefix, ctx.attr.default_metadata)
            if i == executable_group_index:
                _append_binary_args(ctx, exe, path_in_image, top_level, runfiles_config, content_prefix, extra_args, extra_inputs, default_info.files)
            created = create_single_layer(ctx, settings, layer_name, extra_args, extra_inputs, runfiles = [rf])

        layer_info, out, metadata, compact_stream, mtree, ztoc = created
        group_indices.append(i)
        all_layers.append(layer_info)
        if out:
            all_outs.append(out)
        all_metadata.append(metadata)
        if compact_stream:
            all_compact_streams.append(compact_stream)
        all_mtrees.append(mtree)
        if ztoc:
            all_ztocs.append(ztoc)

    output_groups = dict(
        metadata = depset(all_metadata),
        mtree = depset(all_mtrees),
    )
    if all_outs:
        output_groups["layer"] = depset(all_outs)
    if all_compact_streams:
        output_groups["experimental_compact_stream"] = depset(all_compact_streams)
    if all_ztocs:
        output_groups["ztoc"] = depset(all_ztocs)
    default_files = all_outs if all_outs else all_compact_streams
    return [
        DefaultInfo(files = depset(default_files)),
        OutputGroupInfo(**output_groups),
        LayersInfo(layers = all_layers),
    ], group_indices

def _write_report(ctx, resolved, group_indices, layers):
    # Keep the policy plan, including empty groups and membership diagnostics.
    # Output names are not predictable from the plan: a layer may come from
    # a dependency's aspect, another configuration, or a compact stream.
    plan = packager.policy_report(resolved, hash_fn = hash63)
    plan["layers"] = []
    for group in plan["groups"]:
        group["layer_index"] = None
    for i, layer in enumerate(layers):
        group_index = group_indices[i]
        if group_index != None:
            plan["groups"][group_index]["layer_index"] = i
        plan["layers"].append(dict(
            group_index = group_index,
            archive = layer.blob.path if layer.blob else None,
            compact_stream = layer.compact_stream.path if layer.compact_stream else None,
        ))
    report = ctx.actions.declare_file(ctx.label.name + ".runfiles_groups.json")
    ctx.actions.write(report, json.encode_indent(plan))
    return report

def _layer_from_binary_impl(ctx):
    run_info = _binary(ctx)[_BinaryRunInfo]
    exe = ctx.executable.binary
    path_in_image = ctx.attr.path
    if len(path_in_image) == 0:
        if exe.short_path.startswith("../"):
            path_in_image = exe.short_path[3:]
        else:
            path_in_image = "_main/{}".format(exe.short_path)
    elif path_in_image.endswith("/"):
        path_in_image = "{prefix}{basename}".format(
            prefix = path_in_image,
            basename = exe.basename,
        )
    absolute_entrypoint = path_in_image if path_in_image.startswith("/") else "/" + path_in_image

    # Keep the aspect's reusable artifacts. Apply the selected policy and
    # the layer budget once, after collecting the complete binary.
    groups_info = _binary(ctx)[RulesImgRunfilesGroupsInfo]
    resolved = None
    if ctx.attr.include_runfiles and ctx.attr.use_runfiles_groups:
        resolved = packager.plan_with_ops(
            ctx,
            _binary(ctx),
            groups_info,
            RUNFILES_GROUP_LAYERS_OPS,
            max_groups = ctx.attr.layer_budget if ctx.attr.layer_budget > 0 else None,
        )

    # A synthesized dependency includes DefaultInfo.files as well as runfiles.
    # At the root, only the ordinary binary path can place extra outputs according
    # to extra_default_outputs. Keep the opaque group's policy report.
    use_groups = resolved != None and groups_info.fallback == None
    ordered_groups = resolved.groups if use_groups else []
    has_runfiles_groups = bool(ordered_groups)
    runfiles_config = _resolve_runfiles_config(ctx, path_in_image, has_runfiles_groups)

    # A None working_dir carries no opinion: image_manifest then keeps the base
    # image's working directory unless its own working_dir attr is set.
    working_dir = None
    if ctx.attr.include_runfiles and ctx.attr.infer_working_dir:
        effective_runfiles_path = runfiles_config.runfiles_symlink_path if runfiles_config.shared else runfiles_config.runfiles_content_path
        abs_rf = effective_runfiles_path if effective_runfiles_path.startswith("/") else "/" + effective_runfiles_path
        working_dir = "{}/_main".format(abs_rf)

    settings = resolve_layer_settings(ctx)

    # The Go tool's --executable/--runfiles hardcodes {target}.runfiles as prefix.
    # We can only use that fast path when the content path matches that convention.
    can_use_executable_flag = (
        runfiles_config.runfiles_content_path == "{}.runfiles".format(path_in_image) and
        not runfiles_config.shared
    )

    if use_groups:
        executable_group_index = len(ordered_groups) - 1

        # The aspect builds every group layer in shared mode, under the global shared
        # runfiles path, with the global layer settings and without metadata or
        # annotations. Its layers are this target's only if all of that holds here.
        reuse_key = None
        if (runfiles_config.shared and ctx.attr.format_config == None and not ctx.attr.default_metadata and
            not ctx.attr.annotations and ctx.file.annotations_file == None):
            reuse_key = layer_reuse_key(settings, _normalize_path(runfiles_config.runfiles_content_path))
        result, group_indices = _create_grouped_layers(ctx, settings, exe, path_in_image, ordered_groups, runfiles_config, executable_group_index, reuse_key)
    else:
        extra_args = _default_metadata_args(ctx)
        extra_inputs = []

        default_info = _binary(ctx)[DefaultInfo]
        extra_inputs.append(default_info.files)

        runfiles = None
        if ctx.attr.include_runfiles:
            content_prefix = _normalize_path(runfiles_config.runfiles_content_path)

            runfiles = default_info.default_runfiles
            top_level = []
            if runfiles:
                groups, _, top_level = resolve_runfiles([runfiles], runfiles, runfiles_config.forward)
                runfiles = groups[0]
            if can_use_executable_flag:
                extra_args.append("--executable={}={}".format(path_in_image, exe.path))

                if runfiles:
                    runfiles_args = ctx.actions.args()
                    runfiles_args.set_param_file_format("multiline")
                    runfiles_args.use_param_file("--runfiles={}=%s".format(exe.path), use_always = True)
                    runfiles_args.add(DEDUP_BY_CONTENT_START)
                    runfiles_args.add_all(runfiles.files, map_each = to_short_path_pair, expand_directories = False, uniquify = True)
                    runfiles_args.add_all(runfiles.symlinks, map_each = symlinks_arg)
                    runfiles_args.add_all(runfiles.root_symlinks, map_each = root_symlinks_arg)
                    runfiles_args.add(DEDUP_BY_CONTENT_END)
                    extra_args.append(runfiles_args)
                    extra_inputs.append(runfiles.files)

                    symlink_inputs = []
                    symlink_inputs.extend([symlink_entry.target_file for symlink_entry in runfiles.symlinks.to_list()])
                    symlink_inputs.extend([symlink_entry.target_file for symlink_entry in runfiles.root_symlinks.to_list()])
                    if len(symlink_inputs) > 0:
                        extra_inputs.append(depset(symlink_inputs))

                    empty_args = ctx.actions.args()
                    empty_args.set_param_file_format("multiline")
                    empty_args.use_param_file("--empty-files-from-file=%s", use_always = True)
                    empty_args.add_all(runfiles.empty_filenames, map_each = empty_runfile_short_path, format_each = "{}/%s".format(content_prefix))
                    extra_args.append(empty_args)

                repo_mapping_manifest = get_repo_mapping_manifest(_binary(ctx))
                if repo_mapping_manifest != None:
                    extra_inputs.append(depset([repo_mapping_manifest]))
                    repo_mapping_args = ctx.actions.args()
                    repo_mapping_args.set_param_file_format("multiline")
                    repo_mapping_args.use_param_file("--add-from-file=%s", use_always = True)
                    repo_mapping_args.add_all([repo_mapping_manifest], map_each = files_arg, format_each = "{}.repo_mapping\0%s".format(_normalize_path(path_in_image)), expand_directories = False)
                    repo_mapping_args.add(DEDUP_BY_CONTENT_START)
                    repo_mapping_args.add_all([repo_mapping_manifest], map_each = files_arg, format_each = "{}/_repo_mapping\0%s".format(content_prefix), expand_directories = False)
                    repo_mapping_args.add(DEDUP_BY_CONTENT_END)
                    extra_args.append(repo_mapping_args)
            else:
                binary_args = ctx.actions.args()
                binary_args.set_param_file_format("multiline")
                binary_args.use_param_file("--add-from-file=%s", use_always = True)
                binary_args.add_all([exe], map_each = files_arg, format_each = "{}\0%s".format(_normalize_path(path_in_image)), expand_directories = False)
                extra_args.append(binary_args)

                if runfiles:
                    runfiles_add_args = ctx.actions.args()
                    runfiles_add_args.set_param_file_format("multiline")
                    runfiles_add_args.use_param_file("--add-from-file=%s", use_always = True)
                    runfiles_add_args.add(DEDUP_BY_CONTENT_START)
                    runfiles_add_args.add_all(runfiles.files, map_each = to_short_path_pair, format_each = "{}/%s".format(content_prefix), expand_directories = False, uniquify = True)
                    runfiles_add_args.add_all(runfiles.symlinks, map_each = symlinks_arg, format_each = "{}/%s".format(content_prefix))
                    runfiles_add_args.add_all(runfiles.root_symlinks, map_each = root_symlinks_arg, format_each = "{}/%s".format(content_prefix))
                    runfiles_add_args.add(DEDUP_BY_CONTENT_END)
                    extra_args.append(runfiles_add_args)
                    extra_inputs.append(runfiles.files)

                    symlink_inputs = []
                    symlink_inputs.extend([symlink_entry.target_file for symlink_entry in runfiles.symlinks.to_list()])
                    symlink_inputs.extend([symlink_entry.target_file for symlink_entry in runfiles.root_symlinks.to_list()])
                    if len(symlink_inputs) > 0:
                        extra_inputs.append(depset(symlink_inputs))

                    empty_args = ctx.actions.args()
                    empty_args.set_param_file_format("multiline")
                    empty_args.use_param_file("--empty-files-from-file=%s", use_always = True)
                    empty_args.add_all(runfiles.empty_filenames, map_each = empty_runfile_short_path, format_each = "{}/%s".format(content_prefix))
                    extra_args.append(empty_args)

                    _append_shared_runfiles_symlink_args(ctx, runfiles_config, content_prefix, top_level, extra_args)

                repo_mapping_manifest = get_repo_mapping_manifest(_binary(ctx))
                if repo_mapping_manifest != None:
                    extra_inputs.append(depset([repo_mapping_manifest]))
                    repo_mapping_args = ctx.actions.args()
                    repo_mapping_args.set_param_file_format("multiline")
                    repo_mapping_args.use_param_file("--add-from-file=%s", use_always = True)
                    repo_mapping_args.add_all([repo_mapping_manifest], map_each = files_arg, format_each = "{}.repo_mapping\0%s".format(_normalize_path(path_in_image)), expand_directories = False)
                    repo_mapping_args.add(DEDUP_BY_CONTENT_START)
                    repo_mapping_args.add_all([repo_mapping_manifest], map_each = files_arg, format_each = "{}/_repo_mapping\0%s".format(
                        _normalize_path(runfiles_config.runfiles_symlink_path) if runfiles_config.shared else content_prefix,
                    ), expand_directories = False)
                    repo_mapping_args.add(DEDUP_BY_CONTENT_END)
                    extra_args.append(repo_mapping_args)

            _append_extra_default_files(ctx, default_info.files, exe, path_in_image, extra_args, extra_inputs)
        else:
            binary_file_args = ctx.actions.args()
            binary_file_args.set_param_file_format("multiline")
            binary_file_args.use_param_file("--add-from-file=%s", use_always = True)
            binary_file_args.add_all(["{}\0{}{}".format(_normalize_path(path_in_image), file_type(exe), exe.path)])
            extra_args.append(binary_file_args)
            _append_extra_default_files(ctx, default_info.files, exe, path_in_image, extra_args, extra_inputs)

        result = create_tar_layer(ctx, settings, extra_args = extra_args, extra_inputs = extra_inputs, runfiles = [runfiles] if runfiles else [])

        # Opaque roots use the ordinary single binary layer.
        group_indices = [0 if resolved != None and len(resolved.groups) == 1 else None]

    if resolved != None:
        default, outputs, layers = result
        report = _write_report(ctx, resolved, group_indices, layers.layers)
        fields = {field: getattr(outputs, field) for field in dir(outputs) if field not in ["to_json", "to_proto"]}
        result = [default, OutputGroupInfo(**dict(fields, runfiles_groups = depset([report]))), layers]

    return result + [
        ImageLayerConfigInfo(
            entrypoint = [absolute_entrypoint],
            cmd = run_info.args,
            env = run_info.env,
            working_dir = working_dir,
            working_dir_is_symlink = working_dir != None and runfiles_config.forward,
        ),
    ]

# Attributes that control the layout of the binary layer. They are reused by
# image_from_binary, which forwards them to its layer_from_binary target.
layer_from_binary_layout_attrs = {
    "runfiles_path": attr.string(
        mandatory = False,
        doc = """\
Optional path of the runfiles directory of the binary inside the image.
If unset, this defaults to the path of the binary with a .runfiles suffix (e.g., "_main/cmd/server/server_/server.runfiles").
Set `runfiles_path` to preserve a directory name embedded in an executable when renaming it.
""",
    ),
    "runfiles_shared_path": attr.string(
        mandatory = False,
        doc = """\
Optional path of the shared runfiles directory inside the image.
This is only used when runfiles sharing is enabled and has a global default.
""",
    ),
    "runfiles_sharing_mode": attr.string(
        mandatory = False,
        doc = """\
How to process runfiles.
Runfiles can either be placed next to the executable (in a directory with a .runfiles suffix, the runfiles_path attribute),
or placed in a shared runfiles path. In shared mode, top-level entries under `runfiles_path` link into `runfiles_shared_path` unless the paths coincide.

Possible settings:

* `"auto"`: Share runfiles based on the global default and based on the presence of `RunfilesGroupInfo`.
    Globally, runfiles sharing can be set to `"shared"`, `"private"`, or `"auto"`, where auto shares runfiles if `RunfilesGroupInfo` is provided.
* `"shared"`: Always share runfiles.
* `"private"`: Never share runfiles
""",
        default = "auto",
        values = ["auto", "shared", "private"],
    ),
    "default_metadata": attr.string(
        default = "",
        doc = """JSON-encoded default metadata to apply to all files in the layers.
Can include fields like mode, uid, gid, uname, gname, mtime, pax_records, and pax_records_base64.
Applies to regular files (including tree contents) and symlinks. Generated
directories inherit only mtime, retaining their default mode and ownership.
Symlinks skip its `SCHILY.xattr.user.*` PAX records, because Linux only allows
`user.*` xattrs on regular files and directories; per-file metadata is applied as written.

Accepts the same value as image_layer's attribute of the same name, so
img/layer.bzl's file_metadata() builds it.""",
    ),
}

layer_from_binary = rule(
    implementation = _layer_from_binary_impl,
    doc = """Creates a container image layer from a *_binary target.

This rule packages a binary executable and its runfiles into a layer, and additionally
provides image configuration (entrypoint, cmd, env, working_dir) via ImageLayerConfigInfo.
When used as a layer in image_manifest, the configuration is automatically applied to the
image with Dockerfile-like semantics.

Bazel expands and tokenizes each string in the binary's `args` to form the image
`cmd`. An explicit image `cmd` is used verbatim. The binary's `env` attribute (or
RunEnvironmentInfo provider) becomes `env`, and the binary path becomes the `entrypoint`.
With runfiles included, the inferred working directory is `<runfiles_path>/_main`.
When this is a link into a shared tree, the image also defaults `PWD` to that logical
directory so a shell launcher invoked by relative path can locate its `.runfiles` ancestor.
An explicit `PWD` takes precedence. If you supply `env_file`, set `PWD` there if needed.
A different working directory disables this default. For a nested JVM launcher
invoked by absolute path, use its path through the conventional `.runfiles` tree,
or set `JAVA_RUNFILES` to that tree so the launcher can find its repository mapping.
Set `infer_working_dir = False` to leave the working directory unset, so the base image's
working directory (or image_manifest's own `working_dir` attribute) applies instead.

In addition to the executable and its runfiles, any other default outputs of the binary
target (the rest of `DefaultInfo.files`) are copied into the layer, each placed at the same
location relative to the executable that it has in the source tree.

If the binary's rules describe its runfiles groups (see rules_runfiles_group), the runfiles are
split into separate layers based on the groups. This allows for better caching: stable layers
(interpreter, stdlib) change infrequently and can be shared, while the application code layer
changes with each build. Layers are emitted in the groups' `rank` order (lowest first), so
foundational content ends up in the earliest, most cacheable layers. The executable
comes last. Set `policy` to a `runfiles_group_policy` target to assign inputs to
layers. The first matching entry in `groups` wins. Use `rest = "one"` to put all
unclaimed inputs together, or omit `rest` for automatic merging.

When the number of groups exceeds what is practical for a container image, use `layer_budget`
to merge groups toward a soft target. The merge algorithm respects group rank (only merges
within the same rank), do_not_merge flags, merge affinity (groups sharing an affinity are
preferred merge partners), and weight hints (lighter groups merge first).

With `use_runfiles_groups = True`, request `--output_groups=runfiles_groups` to inspect
`<target>.runfiles_groups.json`. Each entry in `groups` has a readable `display_name`,
such as `application`, `ml#0`, `repo#main`, or `merged#<hash>`. Check `members` for the
original groups. The hash describes membership and stays the same across content edits.

The report keeps all planned `groups`. A group's zero-based `layer_index` points into
`layers`, or is `null` when the group emits nothing. Synthetic empty files from the
binary's runfiles count as content. The executable always needs a layer.
The `layers` list follows the output order of this target, excluding any base image
or other targets. Each entry gives the zero-based `group_index` and execution-root
paths `archive` and `compact_stream` (`null` when unavailable). Use these paths for
reused layers too. An opaque binary with no matching group has a null `group_index`.

Within a group, independent files are ordered by destination to avoid changing
archive digests when only depset traversal changes. Layer order is preserved.
If several surviving entries claim a destination, the binary's original default runfiles
determine the payload before layers are written. An ambiguous conflict fails the build.
Bazel 7 lacks file type information for declared symlinks. Use Bazel 8 or newer
for runfiles containing relative symlink artifacts.

Use `drop` on the policy to omit groups supplied by a base image. Check
`excluded` in the report for removed members. In shared runfiles mode the base
must also supply the launcher links for any repositories omitted entirely.
The policy removes groups before collision resolution. Dropping a group leaves
other claims on its paths in place. For example, if an ordinary file and a root
symlink from different groups claim the same path, dropping only the symlink
allows the file to overwrite the base. Use strict overlap checks on producers
and omit all claims on any path that must come from the base.

Renaming the entrypoint does not rewrite an ELF RUNPATH. If the binary
searches under `$ORIGIN/app.runfiles` but is installed as `/opt/wrapped`,
set `runfiles_path = "/opt/app.runfiles"` or retain the original basename.
If a launcher needs both names, add an explicit symlink in another layer.
See [Renaming a dynamically linked executable](image.md#renaming-a-dynamically-linked-executable).

Example:

```python
load("@rules_img//img:layer.bzl", "layer_from_binary")
load("@rules_img//img:image.bzl", "image_manifest")

# Package a Go binary with its runfiles
layer_from_binary(
    name = "app_layer",
    binary = "//cmd/server",
)

# Use in an image - entrypoint, cmd, env, and working_dir are set automatically
image_manifest(
    name = "image",
    base = "@distroless_base",
    layers = [":app_layer"],
)

# Override the path inside the image
layer_from_binary(
    name = "custom_path_layer",
    binary = "//cmd/server",
    path = "/usr/local/bin/",
)

# Without runfiles (static binary)
layer_from_binary(
    name = "static_layer",
    binary = "//cmd/server",
    path = "/usr/local/bin/server",
    include_runfiles = False,
)
```

### Output groups

- `mtree`: one [mtree](https://man.freebsd.org/cgi/man.cgi?mtree(5)) text file per produced layer
""",
    attrs = packager.with_policy({
        "binary": attr.label(
            doc = """The *_binary target to package into the layer.

The binary's `args` and `env` attributes are extracted and provided as image configuration
(cmd and env) via ImageLayerConfigInfo. The `data` attribute is used for `$(location)` expansion
in args and env values.

If the binary's rules describe its runfiles groups, the runfiles are split into separate layers
per group.""",
            executable = True,
            mandatory = True,
            cfg = reset_compact_image_transition,
            aspects = [
                _binary_run_info_extraction_aspect,
                runfiles_group_layers_aspect,
            ],
        ),
        "use_runfiles_groups": attr.bool(
            default = False,
            doc = """\
Whether to split the binary's runfiles into one layer per runfiles group.

Off by default: the binary is packaged as a single layer, and the aspect that collects
runfiles groups does not walk the binary's dependencies (on Bazel 9 and newer; older
versions visit them but do no work). When True, and the binary's rules describe their
runfiles groups (see rules_runfiles_group), each nonempty group becomes a layer.
The aspect can share target-owned layers, named foundation and third-party
layers, and merges. Other contributions are packaged after grouping.

Must not be a select(): it is passed to that aspect as a parameter, and Bazel rejects a
configurable value there.
""",
        ),
        "path": attr.string(
            mandatory = False,
            doc = """\
Optional path of the binary inside the image.
If the path ends with a slash ("/"), the basename of the binary will be automatically appended.
If unset, this defaults to the rlocationpath of the binary (e.g., "_main/cmd/server/server_/server").
""",
        ),
        "infer_working_dir": attr.bool(
            default = True,
            doc = """\
Whether to infer the image's working directory from the binary's runfiles tree.

When True (default) and `include_runfiles` is True, `ImageLayerConfigInfo.working_dir`
is set to the main workspace directory inside the runfiles tree
(e.g. "/_main/cmd/server/server_/server.runfiles/_main"), which is the directory a
binary launched through the runfiles convention expects to run in.

When False, `ImageLayerConfigInfo.working_dir` is None, which carries no opinion:
`image_manifest` then keeps the base image's working directory, unless its own
`working_dir` attribute is set explicitly.
""",
        ),
        "layer_budget": attr.int(
            default = 0,
            doc = """\
Soft target for the total number of layers produced by this rule.
If set to a value > 0 and the binary is split into runfiles groups, groups are merged
using the merge algorithm from rules_runfiles_group. The algorithm respects
group rank (only merges within the same rank), do_not_merge flags, merge affinity
(groups sharing an affinity are preferred merge partners), and weight hints
(lighter groups merge first).

The executable and supporting files go in the explicit executable group or
the binary's own label group. If neither exists, the planner reserves a layer
for them. Each named policy output also consumes one slot in the budget.
Rank boundaries and protected outputs can force the actual count above the
requested budget. Set zero to disable the limit.
""",
        ),
    } | layer_from_binary_layout_attrs | layer_attrs.common),
    toolchains = TOOLCHAINS,
    provides = [LayersInfo],
)
