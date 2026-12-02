"""Unit tests for file_capabilities.

Expected values were computed with Python's struct.pack("<5I", ...) and base64.
"""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load(
    "@rules_img//img/util:linux_capabilities.bzl",
    "CAP_ALL",
    "CAP_BPF",
    "CAP_CHECKPOINT_RESTORE",
    "CAP_CHOWN",
    "CAP_NET_BIND_SERVICE",
    "CAP_SETUID",
    "file_capabilities",
)

_KEY = "SCHILY.xattr.security.capability"

def _file_capabilities_test_impl(ctx):
    env = unittest.begin(ctx)

    # setcap cap_setuid=+ep, the value from bazel-contrib/rules_img#912.
    asserts.equals(
        env,
        {_KEY: "AQAAAoAAAAAAAAAAAAAAAAAAAAA="},
        file_capabilities(permitted = CAP_SETUID),
    )
    asserts.equals(
        env,
        {_KEY: "AAAAAgAEAAAAAAAAAAAAAAAAAAA="},
        file_capabilities(permitted = CAP_NET_BIND_SERVICE, effective = False),
    )

    # CAP_BPF lives in the high word.
    asserts.equals(
        env,
        {_KEY: "AQAAAoAAAAABAAAAgAAAAAAAAAA="},
        file_capabilities(permitted = CAP_BPF | CAP_SETUID, inheritable = CAP_CHOWN),
    )
    asserts.equals(
        env,
        {_KEY: "AQAAAv///////////wEAAP8BAAA="},
        file_capabilities(permitted = CAP_ALL, inheritable = CAP_ALL),
    )
    asserts.equals(env, (CAP_CHECKPOINT_RESTORE << 1) - 1, CAP_ALL)
    return unittest.end(env)

_file_capabilities_test = unittest.make(_file_capabilities_test_impl)

def linux_capabilities_test_suite(name):
    unittest.suite(
        name,
        _file_capabilities_test,
    )
