<!-- Generated with Stardoc: http://skydoc.bazel.build -->

Linux capability constants and a helper to set file capabilities in a layer.

Each `CAP_*` constant is a **mask** (`1 << n`), not the capability number `n` used in
`<linux/capability.h>`, so capabilities combine with `|`:

```starlark
load("@rules_img//img:layer.bzl", "file_metadata")
load("@rules_img//img/util:linux_capabilities.bzl", "CAP_NET_BIND_SERVICE", "CAP_SETUID", "file_capabilities")

file_metadata(
    mode = "0755",
    pax_records_base64 = file_capabilities(permitted = CAP_SETUID | CAP_NET_BIND_SERVICE),
)
```

`CAP_ALL` is the union of every capability defined here.

Defined capabilities: `CAP_CHOWN`, `CAP_DAC_OVERRIDE`, `CAP_DAC_READ_SEARCH`, `CAP_FOWNER`, `CAP_FSETID`, `CAP_KILL`, `CAP_SETGID`, `CAP_SETUID`, `CAP_SETPCAP`, `CAP_LINUX_IMMUTABLE`, `CAP_NET_BIND_SERVICE`, `CAP_NET_BROADCAST`, `CAP_NET_ADMIN`, `CAP_NET_RAW`, `CAP_IPC_LOCK`, `CAP_IPC_OWNER`, `CAP_SYS_MODULE`, `CAP_SYS_RAWIO`, `CAP_SYS_CHROOT`, `CAP_SYS_PTRACE`, `CAP_SYS_PACCT`, `CAP_SYS_ADMIN`, `CAP_SYS_BOOT`, `CAP_SYS_NICE`, `CAP_SYS_RESOURCE`, `CAP_SYS_TIME`, `CAP_SYS_TTY_CONFIG`, `CAP_MKNOD`, `CAP_LEASE`, `CAP_AUDIT_WRITE`, `CAP_AUDIT_CONTROL`, `CAP_SETFCAP`, `CAP_MAC_OVERRIDE`, `CAP_MAC_ADMIN`, `CAP_SYSLOG`, `CAP_WAKE_ALARM`, `CAP_BLOCK_SUSPEND`, `CAP_AUDIT_READ`, `CAP_PERFMON`, `CAP_BPF`, `CAP_CHECKPOINT_RESTORE`.

<a id="file_capabilities"></a>

## file_capabilities

<pre>
load("@rules_img//img/util:linux_capabilities.bzl", "file_capabilities")

file_capabilities(*, <a href="#file_capabilities-permitted">permitted</a>, <a href="#file_capabilities-inheritable">inheritable</a>, <a href="#file_capabilities-effective">effective</a>)
</pre>

Returns PAX records that give a file Linux capabilities, like `setcap`.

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


**PARAMETERS**


| Name  | Description | Default Value |
| :------------- | :------------- | :------------- |
| <a id="file_capabilities-permitted"></a>permitted |  Mask of capabilities in the file's permitted set.   |  none |
| <a id="file_capabilities-inheritable"></a>inheritable |  Mask of capabilities in the file's inheritable set.   |  `0` |
| <a id="file_capabilities-effective"></a>effective |  Whether the permitted capabilities become effective when the file is executed (the `e` in `+ep`). Leave this on for programs that don't raise their own capabilities.   |  `True` |

**RETURNS**

Dict with the `SCHILY.xattr.security.capability` PAX record, its value in base64.


