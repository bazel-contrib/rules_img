"""Linux capability constants and a helper to set file capabilities in a layer.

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
"""

load("//img/private:linux_capabilities.bzl", _file_capabilities = "file_capabilities")

file_capabilities = _file_capabilities

CAP_CHOWN = 1 << 0
CAP_DAC_OVERRIDE = 1 << 1
CAP_DAC_READ_SEARCH = 1 << 2
CAP_FOWNER = 1 << 3
CAP_FSETID = 1 << 4
CAP_KILL = 1 << 5
CAP_SETGID = 1 << 6
CAP_SETUID = 1 << 7
CAP_SETPCAP = 1 << 8
CAP_LINUX_IMMUTABLE = 1 << 9
CAP_NET_BIND_SERVICE = 1 << 10
CAP_NET_BROADCAST = 1 << 11
CAP_NET_ADMIN = 1 << 12
CAP_NET_RAW = 1 << 13
CAP_IPC_LOCK = 1 << 14
CAP_IPC_OWNER = 1 << 15
CAP_SYS_MODULE = 1 << 16
CAP_SYS_RAWIO = 1 << 17
CAP_SYS_CHROOT = 1 << 18
CAP_SYS_PTRACE = 1 << 19
CAP_SYS_PACCT = 1 << 20
CAP_SYS_ADMIN = 1 << 21
CAP_SYS_BOOT = 1 << 22
CAP_SYS_NICE = 1 << 23
CAP_SYS_RESOURCE = 1 << 24
CAP_SYS_TIME = 1 << 25
CAP_SYS_TTY_CONFIG = 1 << 26
CAP_MKNOD = 1 << 27
CAP_LEASE = 1 << 28
CAP_AUDIT_WRITE = 1 << 29
CAP_AUDIT_CONTROL = 1 << 30
CAP_SETFCAP = 1 << 31
CAP_MAC_OVERRIDE = 1 << 32
CAP_MAC_ADMIN = 1 << 33
CAP_SYSLOG = 1 << 34
CAP_WAKE_ALARM = 1 << 35
CAP_BLOCK_SUSPEND = 1 << 36
CAP_AUDIT_READ = 1 << 37
CAP_PERFMON = 1 << 38
CAP_BPF = 1 << 39
CAP_CHECKPOINT_RESTORE = 1 << 40

CAP_ALL = (1 << 41) - 1
