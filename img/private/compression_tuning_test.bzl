"""Analysis tests for compression level, jobs, and zstd window tuning."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("@bazel_skylib//rules:write_file.bzl", "write_file")
load("//img/private:layer.bzl", "image_layer")

# buildifier: disable=canonical-repository
_COMPRESS_SETTING = "@@//img/settings:compress"

# buildifier: disable=canonical-repository
_JOBS_SETTING = "@@//img/settings:compression_jobs"

# buildifier: disable=canonical-repository
_LEVEL_SETTING = "@@//img/settings:compression_level"

# buildifier: disable=canonical-repository
_WINDOW_SETTING = "@@//img/settings:zstd_window_log"

def _flag_value(env, flag):
    for action in analysistest.target_actions(env):
        if action.mnemonic == "LayerTar":
            argv = action.argv
            for i, arg in enumerate(argv):
                if arg == flag:
                    return argv[i + 1]
    return None

def _gzip_jobs_test_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.equals(env, ctx.attr.expected_jobs, _flag_value(env, "--compressor-jobs"))
    return analysistest.end(env)

def _gzip_jobs_test(mode, jobs, expected):
    return analysistest.make(
        _gzip_jobs_test_impl,
        attrs = {"expected_jobs": attr.string(default = expected)},
        config_settings = {
            "//command_line_option:compilation_mode": mode,
            _COMPRESS_SETTING: "gzip",
            _JOBS_SETTING: jobs,
        },
    )

_gzip_jobs_fastbuild_test = _gzip_jobs_test("fastbuild", "auto", "2")
_gzip_jobs_opt_test = _gzip_jobs_test("opt", "auto", "1")
_gzip_jobs_nproc_test = _gzip_jobs_test("fastbuild", "nproc", "nproc")
_gzip_jobs_one_test = _gzip_jobs_test("fastbuild", "1", "1")
_gzip_jobs_four_test = _gzip_jobs_test("opt", "4", "4")

def _gzip_level_on_zstd_test_impl(ctx):
    env = analysistest.begin(ctx)

    # The gzip-only level 6 is ignored, leaving fastbuild's default of 1.
    asserts.equals(env, "1", _flag_value(env, "--compression-level"))
    return analysistest.end(env)

_gzip_level_on_zstd_test = analysistest.make(
    _gzip_level_on_zstd_test_impl,
    config_settings = {
        "//command_line_option:compilation_mode": "fastbuild",
        _COMPRESS_SETTING: "zstd",
        _LEVEL_SETTING: "6",
    },
)

def _gzip_level_kept_test_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.equals(env, "6", _flag_value(env, "--compression-level"))
    return analysistest.end(env)

_gzip_level_kept_test = analysistest.make(
    _gzip_level_kept_test_impl,
    config_settings = {
        "//command_line_option:compilation_mode": "fastbuild",
        _COMPRESS_SETTING: "gzip",
        _LEVEL_SETTING: "6",
    },
)

def _zstd_window_log_test_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.equals(env, "27", _flag_value(env, "--zstd-window-log"))
    asserts.equals(env, "4", _flag_value(env, "--compression-level"))
    return analysistest.end(env)

_zstd_window_log_test = analysistest.make(
    _zstd_window_log_test_impl,
    config_settings = {
        _COMPRESS_SETTING: "zstd",
        _LEVEL_SETTING: "4",
        _WINDOW_SETTING: "27",
    },
)

def _gzip_ignores_window_log_test_impl(ctx):
    env = analysistest.begin(ctx)
    asserts.equals(env, None, _flag_value(env, "--zstd-window-log"))
    asserts.equals(env, "6", _flag_value(env, "--compression-level"))
    return analysistest.end(env)

_gzip_ignores_window_log_test = analysistest.make(
    _gzip_ignores_window_log_test_impl,
    config_settings = {
        _COMPRESS_SETTING: "gzip",
        _LEVEL_SETTING: "6",
        _WINDOW_SETTING: "27",
    },
)

def compression_tuning_test_suite(name):
    """Declare analysis tests for compression_tuning_args.

    Args:
        name: Name for the test suite.
    """
    content = name + "_content"
    write_file(
        name = content,
        out = content + ".txt",
        content = ["hello\n"],
        tags = ["manual"],
    )

    subject = name + "_subject"
    image_layer(
        name = subject,
        srcs = {"/app/hello.txt": ":" + content},
        estargz = "disabled",
        format = "tar",
        tags = ["manual"],
        zstd_chunked = "disabled",
    )

    tests = {
        "gzip_jobs_fastbuild": _gzip_jobs_fastbuild_test,
        "gzip_jobs_opt": _gzip_jobs_opt_test,
        "gzip_jobs_nproc": _gzip_jobs_nproc_test,
        "gzip_jobs_one": _gzip_jobs_one_test,
        "gzip_jobs_four": _gzip_jobs_four_test,
        "gzip_level_on_zstd": _gzip_level_on_zstd_test,
        "gzip_level_kept": _gzip_level_kept_test,
        "zstd_window_log": _zstd_window_log_test,
        "gzip_ignores_window_log": _gzip_ignores_window_log_test,
    }
    for test_name, test_rule in tests.items():
        test_rule(
            name = name + "_" + test_name + "_test",
            size = "small",
            target_under_test = ":" + subject,
        )

    native.test_suite(
        name = name,
        tests = [":" + name + "_" + test_name + "_test" for test_name in tests],
    )
