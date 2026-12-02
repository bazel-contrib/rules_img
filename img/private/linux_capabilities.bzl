"""Encoding of Linux file capabilities (the `security.capability` xattr)."""

load(":base64.bzl", "base64_encode", "le32")

_XATTR_KEY = "SCHILY.xattr.security.capability"

# VFS_CAP_REVISION_2 from <linux/capability.h>: 64 capability bits, 20 bytes.
_VFS_CAP_REVISION_2 = 0x02000000
_VFS_CAP_FLAGS_EFFECTIVE = 0x000001

_U32 = (1 << 32) - 1

def _check_mask(name, mask):
    if type(mask) != "int":
        fail("file_capabilities: {} must be an int, got {}".format(name, type(mask)))
    if mask < 0 or mask >= (1 << 64):
        fail("file_capabilities: {} = {} is not a 64-bit capability mask".format(name, mask))

def file_capabilities(*, permitted, inheritable = 0, effective = True):
    """Returns PAX records that give a file Linux capabilities, like `setcap`.

    The result goes to the `pax_records_base64` argument of `file_metadata`. Combine
    capabilities with `|`:

    ```starlark
    load("@rules_img//img:layer.bzl", "file_metadata", "image_layer")
    load(
        "@rules_img//img/util:linux_capabilities.bzl",
        "CAP_NET_BIND_SERVICE",
        "CAP_SETUID",
        "file_capabilities",
    )

    image_layer(
        name = "layer",
        srcs = {"/usr/bin/server": ":server"},
        file_metadata = {
            "/usr/bin/server": file_metadata(
                mode = "0755",
                # Equivalent to `setcap cap_setuid,cap_net_bind_service=+ep`.
                pax_records_base64 = file_capabilities(
                    permitted = CAP_SETUID | CAP_NET_BIND_SERVICE,
                ),
            ),
        },
    )
    ```

    The value is a revision 2 `vfs_cap_data`, the form `setcap` writes outside a user
    namespace. A rootless runtime that extracts the layer has the kernel store it in
    the namespaced (revision 3) form.

    Args:
        permitted: Mask of capabilities in the file's permitted set.
        inheritable: Mask of capabilities in the file's inheritable set.
        effective: Whether the permitted capabilities become effective when the file is
            executed (the `e` in `+ep`). Leave this on for programs that don't raise
            their own capabilities.

    Returns:
        Dict with the `SCHILY.xattr.security.capability` PAX record, its value in base64.
    """
    _check_mask("permitted", permitted)
    _check_mask("inheritable", inheritable)
    if type(effective) != "bool":
        fail("file_capabilities: effective must be a bool, got {}".format(type(effective)))

    magic = _VFS_CAP_REVISION_2
    if effective:
        magic |= _VFS_CAP_FLAGS_EFFECTIVE
    data = (
        le32(magic) +
        le32(permitted & _U32) +
        le32(inheritable & _U32) +
        le32(permitted >> 32) +
        le32(inheritable >> 32)
    )
    return {_XATTR_KEY: base64_encode(data)}
