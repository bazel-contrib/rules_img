//go:build darwin

#include "textflag.h"

// dlsym is the only symbol bound at link time. Every libxpc function is looked
// up through it on first use (see lib in xpc_darwin.go).
TEXT libc_dlsym_trampoline<>(SB),NOSPLIT,$0-0
	JMP	libc_dlsym(SB)

GLOBL	·libc_dlsym_trampoline_addr(SB), RODATA, $8
DATA	·libc_dlsym_trampoline_addr(SB)/8, $libc_dlsym_trampoline<>(SB)

// noop_block_invoke is the invoke function of the connection event handler
// block. libxpc calls it with the C ABI on a dispatch thread that the Go
// runtime knows nothing about, so it must not touch the stack, the Go ABI
// registers or any Go state: it returns immediately. RET has the same
// spelling on amd64 and arm64.
TEXT noop_block_invoke<>(SB),NOSPLIT|NOFRAME,$0-0
	RET

GLOBL	·noopBlockInvokeAddr(SB), RODATA, $8
DATA	·noopBlockInvokeAddr(SB)/8, $noop_block_invoke<>(SB)
