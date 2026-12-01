// Package xpc is a minimal, cgo-free client for macOS XPC services.
//
// It talks to libxpc without cgo: the only symbol bound at link time is
// dlsym (via //go:cgo_import_dynamic), and every libxpc function is resolved
// through dlsym on first use and invoked through the runtime's libc call
// trampoline (syscall.syscall6X). Resolving lazily keeps the img binary
// launchable on any macOS version, even one whose libxpc lacks a symbol: the
// failure is reported when a connection is first dialed instead of by dyld at
// process start.
//
// libxpc requires a connection to have an event handler (an Objective-C
// block) before it is resumed. Without cgo there is no way to run Go code on
// the dispatch thread that would invoke it, so the package installs a
// statically allocated global block whose invoke function is a bare RET.
// Replies are therefore only ever received synchronously, through
// xpc_connection_send_message_with_reply_sync, which needs no block.
//
// On platforms other than darwin every entry point returns ErrUnsupported.
package xpc

import (
	"errors"
	"fmt"
)

// ErrUnsupported is returned on platforms without XPC.
var ErrUnsupported = errors.New("xpc is only supported on macOS")

// ConnectionError is an XPC-level error delivered instead of a reply, for
// example when the service is not registered with launchd (connection
// invalid) or exits while a request is outstanding (connection interrupted).
type ConnectionError struct {
	Service     string
	Description string
}

func (e *ConnectionError) Error() string {
	return fmt.Sprintf("xpc connection to %s: %s", e.Service, e.Description)
}
