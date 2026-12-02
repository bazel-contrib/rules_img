"""Unit tests for base64_encode. Expected values come from Python's base64 module."""

load("@bazel_skylib//lib:unittest.bzl", "asserts", "unittest")
load("//img/private:base64.bzl", "base64_encode")

def _base64_test_impl(ctx):
    env = unittest.begin(ctx)
    asserts.equals(env, "", base64_encode([]))
    asserts.equals(env, "/w==", base64_encode([0xff]))
    asserts.equals(env, "/wA=", base64_encode([0xff, 0x00]))
    asserts.equals(env, "AID+", base64_encode([0x00, 0x80, 0xfe]))

    # "hello world"
    asserts.equals(env, "aGVsbG8gd29ybGQ=", base64_encode([104, 101, 108, 108, 111, 32, 119, 111, 114, 108, 100]))
    return unittest.end(env)

_base64_test = unittest.make(_base64_test_impl)

def base64_test_suite(name):
    unittest.suite(name, _base64_test)
