#!/usr/bin/env bash
# rules_bazel_integration_test supplies the client and the fixture directory.
set -euo pipefail
source e2e/bonanza_cluster.sh
bonanza_dir=$(dirname "$BIT_BAZEL_BINARY")

# Apply fixes only in the temporary workspace uploaded to Bonanza.
patch_module() {
    local module=$1 patch=$2
    cp -L "$patch" "$module.patch"
    printf '\nsingle_version_override(module_name = "%s", patches = ["//:%s.patch"])\n' "$module" "$module" >> MODULE.bazel
}

# Bonanza uploads whole modules and rejects symlinks out of a module. Materialize
# the runfiles in the layout used by the fixtures' local_path_override calls.
root="$TEST_TMPDIR/rules_img"
fixture="$(basename "$BIT_WORKSPACE_DIR")"
mkdir -p "$root/e2e"
cp -RL BUILD.bazel LICENSE img prebuilt_lockfile.json img_tool "$root/"
mv "$root/img/private/release/module_bazel_release_prep/cleaned_module.bazel" "$root/MODULE.bazel"
# Exclude separately uploaded modules from the @rules_img package query.
echo 'ignore_directories(["e2e", "img_tool", "modules"])' > "$root/REPO.bazel"
cp -RL "$BIT_WORKSPACE_DIR" "$root/e2e/$fixture"
if [[ "$fixture" == python ]]; then
    mkdir -p "$root/modules"
    cp -RL modules/rules_img_sbom "$root/modules/"
fi

# Exclude local rc and environment files from the staged sources.
find "$root" -type f \( -name '.bazelrc.user' -o -name '.env' \) -delete
runfiles=$PWD
cd "$root/e2e/$fixture"
# Reuse the fixes for recursive Starlark values and config_feature_flag
# from Bonanza's own MODULE.bazel.
patch_module rules_python "$bonanza_dir/patches/rules_python/recursive-enum.diff"
patch_module rules_android "$bonanza_dir/patches/rules_android/config_feature_flag.diff"

build_options=()
if [[ "$fixture" == cc ]]; then
    # Bonanza's MODULE.bazel parser rejects include().
    test -r toolchain.MODULE.bazel
    sed '/^include("\/\/:toolchain\.MODULE\.bazel")$/ {
        r toolchain.MODULE.bazel
        d
    }' MODULE.bazel > MODULE.bazel.tmp
    mv MODULE.bazel.tmp MODULE.bazel
elif [[ "$fixture" == generic ]]; then
    # Bonanza forwards archive_override attributes directly to http_archive.
    sed '/^archive_override(/,/^)/s/patch_strip = 2/patch_args = ["-p2"]/' MODULE.bazel > MODULE.bazel.tmp
    mv MODULE.bazel.tmp MODULE.bazel
    build_options+=(--@rules_runfiles_group//runfiles_group:enabled=true)
elif [[ "$fixture" == go ]]; then
    # Bonanza only supplies the implicit args attribute on tests. Declare
    # it explicitly on the executable rules used here and in the Python fixture.
    patch_module rules_go "$runfiles/e2e/bonanza_rules_go.patch"
    build_options+=(--define=CHEESE=gouda)
elif [[ "$fixture" == python ]]; then
    # Use config.string_list(repeatable = True) for the interpreter flags.
    patch_module aspect_rules_py "$runfiles/e2e/bonanza_aspect_rules_py.patch"
    # Also use the apparent @platforms name in compile_pip_requirements.
    cat "$runfiles/e2e/bonanza_rules_python.patch" >> rules_python.patch
fi

if [[ -z "${BONANZA_BAZELRC:-}" ]]; then
    start_cluster "$bonanza_dir"
fi

# Avoid Bazel-only startup and CI options in the workspace and home rc files.
read -r -a startup_options <<< "${BIT_STARTUP_OPTIONS:-}"
client=("$BIT_BAZEL_BINARY" --nosystem_rc --nohome_rc --noworkspace_rc "${startup_options[@]}" "--bazelrc=$BONANZA_BAZELRC")
"${client[@]}" info workspace
"${client[@]}" build --config=bonanza "${build_options[@]}" //...
"${client[@]}" query --config=bonanza @rules_img//...
