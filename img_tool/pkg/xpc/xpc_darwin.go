//go:build darwin

package xpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// Set by xpc_darwin.s.
var (
	libc_dlsym_trampoline_addr uintptr
	noopBlockInvokeAddr        uintptr
)

//go:cgo_import_dynamic libc_dlsym dlsym "/usr/lib/libSystem.B.dylib"

// Implemented in the runtime (runtime/sys_darwin.go) and exported to
// golang.org/x/sys/unix the same way: it switches to the system stack and calls
// fn with the C calling convention.
//
//go:linkname syscall_syscall6X syscall.syscall6X
func syscall_syscall6X(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)

// rtldDefault is RTLD_DEFAULT, ((void *)-2): search every loaded image.
// libxpc and libsystem_blocks are always loaded, because libSystem.B.dylib
// (which every Go binary links) re-exports them.
const rtldDefault = ^uintptr(1)

// xpcErrorKeyDescription is the value of XPC_ERROR_KEY_DESCRIPTION.
const xpcErrorKeyDescription = "XPCErrorDescription"

// blockIsGlobal is BLOCK_IS_GLOBAL from libclosure's Block_private.h.
// _Block_copy returns a global block unchanged and _Block_release ignores it,
// so libxpc never writes to or frees the block below.
const blockIsGlobal = 1 << 28

// blockLiteral and blockDescriptor mirror the Block ABI
// (https://clang.llvm.org/docs/Block-ABI-Apple.html).
type blockDescriptor struct {
	reserved uint64
	size     uint64
}

type blockLiteral struct {
	isa        uintptr
	flags      int32
	reserved   int32
	invoke     uintptr
	descriptor *blockDescriptor
}

var (
	noopBlockDescriptor = blockDescriptor{size: uint64(unsafe.Sizeof(blockLiteral{}))}
	// noopBlock is the connection event handler. It lives in the data segment
	// for the lifetime of the process, so its address stays valid for libxpc.
	noopBlock blockLiteral
)

type library struct {
	typeDictionary uintptr
	typeError      uintptr

	connectionCreateMachService        uintptr
	connectionSetEventHandler          uintptr
	connectionResume                   uintptr
	connectionCancel                   uintptr
	connectionSendMessageWithReplySync uintptr

	dictionaryCreate    uintptr
	dictionarySetString uintptr
	dictionarySetData   uintptr
	dictionarySetBool   uintptr
	dictionarySetInt64  uintptr
	dictionarySetUint64 uintptr
	dictionaryGetString uintptr
	dictionaryGetData   uintptr
	dictionaryGetBool   uintptr
	dictionaryGetInt64  uintptr
	dictionaryGetUint64 uintptr

	getType uintptr
	retain  uintptr
	release uintptr
}

var loadLibrary = sync.OnceValues(func() (*library, error) {
	l := &library{}
	var concreteGlobalBlock uintptr
	symbols := []struct {
		name string
		addr *uintptr
	}{
		// Data symbols: XPC_TYPE_DICTIONARY is &_xpc_type_dictionary, and so on.
		{"_xpc_type_dictionary", &l.typeDictionary},
		{"_xpc_type_error", &l.typeError},
		{"_NSConcreteGlobalBlock", &concreteGlobalBlock},

		{"xpc_connection_create_mach_service", &l.connectionCreateMachService},
		{"xpc_connection_set_event_handler", &l.connectionSetEventHandler},
		{"xpc_connection_resume", &l.connectionResume},
		{"xpc_connection_cancel", &l.connectionCancel},
		{"xpc_connection_send_message_with_reply_sync", &l.connectionSendMessageWithReplySync},
		{"xpc_dictionary_create", &l.dictionaryCreate},
		{"xpc_dictionary_set_string", &l.dictionarySetString},
		{"xpc_dictionary_set_data", &l.dictionarySetData},
		{"xpc_dictionary_set_bool", &l.dictionarySetBool},
		{"xpc_dictionary_set_int64", &l.dictionarySetInt64},
		{"xpc_dictionary_set_uint64", &l.dictionarySetUint64},
		{"xpc_dictionary_get_string", &l.dictionaryGetString},
		{"xpc_dictionary_get_data", &l.dictionaryGetData},
		{"xpc_dictionary_get_bool", &l.dictionaryGetBool},
		{"xpc_dictionary_get_int64", &l.dictionaryGetInt64},
		{"xpc_dictionary_get_uint64", &l.dictionaryGetUint64},
		{"xpc_get_type", &l.getType},
		{"xpc_retain", &l.retain},
		{"xpc_release", &l.release},
	}
	var missing []string
	for _, sym := range symbols {
		*sym.addr = dlsym(sym.name)
		if *sym.addr == 0 {
			missing = append(missing, sym.name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("resolving libxpc symbols: not found: %v", missing)
	}
	noopBlock = blockLiteral{
		isa:        concreteGlobalBlock,
		flags:      blockIsGlobal,
		invoke:     noopBlockInvokeAddr,
		descriptor: &noopBlockDescriptor,
	}
	return l, nil
})

func dlsym(name string) uintptr {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return 0
	}
	r, _, _ := syscall_syscall6X(libc_dlsym_trampoline_addr, rtldDefault, uintptr(unsafe.Pointer(p)), 0, 0, 0, 0)
	runtime.KeepAlive(p)
	return r
}

// cstring returns a NUL-terminated heap copy of s. Strings containing NUL
// cannot be represented and are rejected.
func cstring(s string) (*byte, error) {
	return syscall.BytePtrFromString(s)
}

// cptr converts an address returned by libxpc into a pointer without tripping
// vet's unsafeptr check; the memory is owned by libxpc, not the Go heap.
func cptr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

func goString(addr uintptr) string {
	if addr == 0 {
		return ""
	}
	p := cptr(addr)
	n := 0
	for *(*byte)(unsafe.Add(p, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(p), n))
}

func (l *library) call(fn uintptr, args ...uintptr) uintptr {
	var a [6]uintptr
	copy(a[:], args)
	r, _, _ := syscall_syscall6X(fn, a[0], a[1], a[2], a[3], a[4], a[5])
	return r
}

// Dictionary is an owned reference to an XPC dictionary.
type Dictionary struct {
	lib *library
	obj uintptr
}

// NewDictionary creates an empty XPC dictionary. The caller must Close it.
func NewDictionary() (*Dictionary, error) {
	lib, err := loadLibrary()
	if err != nil {
		return nil, err
	}
	obj := lib.call(lib.dictionaryCreate, 0, 0, 0)
	if obj == 0 {
		return nil, errors.New("xpc_dictionary_create failed")
	}
	return &Dictionary{lib: lib, obj: obj}, nil
}

// Close releases the dictionary.
func (d *Dictionary) Close() {
	if d.obj != 0 {
		d.lib.call(d.lib.release, d.obj)
		d.obj = 0
	}
}

// SetString sets key to a string value.
func (d *Dictionary) SetString(key, value string) error {
	k, err := cstring(key)
	if err != nil {
		return err
	}
	v, err := cstring(value)
	if err != nil {
		return fmt.Errorf("value for xpc key %q: %w", key, err)
	}
	syscall_syscall6X(d.lib.dictionarySetString, d.obj, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(v)), 0, 0, 0)
	runtime.KeepAlive(k)
	runtime.KeepAlive(v)
	return nil
}

// SetData sets key to a data value. libxpc copies the bytes.
func (d *Dictionary) SetData(key string, value []byte) error {
	k, err := cstring(key)
	if err != nil {
		return err
	}
	if len(value) == 0 {
		// libxpc requires a valid pointer even for zero bytes.
		value = []byte{0}[:0:1]
	}
	syscall_syscall6X(d.lib.dictionarySetData, d.obj, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(unsafe.SliceData(value))), uintptr(len(value)), 0, 0)
	runtime.KeepAlive(k)
	runtime.KeepAlive(value)
	return nil
}

// SetBool sets key to a bool value.
func (d *Dictionary) SetBool(key string, value bool) error {
	k, err := cstring(key)
	if err != nil {
		return err
	}
	var v uintptr
	if value {
		v = 1
	}
	syscall_syscall6X(d.lib.dictionarySetBool, d.obj, uintptr(unsafe.Pointer(k)), v, 0, 0, 0)
	runtime.KeepAlive(k)
	return nil
}

// SetInt64 sets key to an int64 value.
func (d *Dictionary) SetInt64(key string, value int64) error {
	k, err := cstring(key)
	if err != nil {
		return err
	}
	syscall_syscall6X(d.lib.dictionarySetInt64, d.obj, uintptr(unsafe.Pointer(k)), uintptr(value), 0, 0, 0)
	runtime.KeepAlive(k)
	return nil
}

// SetUint64 sets key to a uint64 value.
func (d *Dictionary) SetUint64(key string, value uint64) error {
	k, err := cstring(key)
	if err != nil {
		return err
	}
	syscall_syscall6X(d.lib.dictionarySetUint64, d.obj, uintptr(unsafe.Pointer(k)), uintptr(value), 0, 0, 0)
	runtime.KeepAlive(k)
	return nil
}

// String returns the string value of key, and whether it is present and a
// string.
func (d *Dictionary) String(key string) (string, bool) {
	k, err := cstring(key)
	if err != nil {
		return "", false
	}
	r, _, _ := syscall_syscall6X(d.lib.dictionaryGetString, d.obj, uintptr(unsafe.Pointer(k)), 0, 0, 0, 0)
	runtime.KeepAlive(k)
	if r == 0 {
		return "", false
	}
	return goString(r), true
}

// Data returns a copy of the data value of key, and whether it is present and
// a data value. libxpc reports zero-length data as absent.
func (d *Dictionary) Data(key string) ([]byte, bool) {
	k, err := cstring(key)
	if err != nil {
		return nil, false
	}
	var length uintptr
	r, _, _ := syscall_syscall6X(d.lib.dictionaryGetData, d.obj, uintptr(unsafe.Pointer(k)), uintptr(unsafe.Pointer(&length)), 0, 0, 0)
	runtime.KeepAlive(k)
	if r == 0 {
		return nil, false
	}
	return bytes.Clone(unsafe.Slice((*byte)(cptr(r)), length)), true
}

// Bool returns the bool value of key, or false if absent.
func (d *Dictionary) Bool(key string) bool {
	k, err := cstring(key)
	if err != nil {
		return false
	}
	r, _, _ := syscall_syscall6X(d.lib.dictionaryGetBool, d.obj, uintptr(unsafe.Pointer(k)), 0, 0, 0, 0)
	runtime.KeepAlive(k)
	// A C bool is only defined in the low byte of the return register.
	return r&0xff != 0
}

// Int64 returns the int64 value of key, or 0 if absent.
func (d *Dictionary) Int64(key string) int64 {
	k, err := cstring(key)
	if err != nil {
		return 0
	}
	r, _, _ := syscall_syscall6X(d.lib.dictionaryGetInt64, d.obj, uintptr(unsafe.Pointer(k)), 0, 0, 0, 0)
	runtime.KeepAlive(k)
	return int64(r)
}

// Uint64 returns the uint64 value of key, or 0 if absent.
func (d *Dictionary) Uint64(key string) uint64 {
	k, err := cstring(key)
	if err != nil {
		return 0
	}
	r, _, _ := syscall_syscall6X(d.lib.dictionaryGetUint64, d.obj, uintptr(unsafe.Pointer(k)), 0, 0, 0, 0)
	runtime.KeepAlive(k)
	return uint64(r)
}

// Conn is a connection to a launchd-registered XPC Mach service.
type Conn struct {
	lib     *library
	service string

	mu  sync.Mutex
	obj uintptr // 0 once closed
}

// Dial connects to the named Mach service. Connecting is lazy in libxpc: an
// unknown or unavailable service is only reported, as a *ConnectionError, by
// the first Send.
func Dial(service string) (*Conn, error) {
	lib, err := loadLibrary()
	if err != nil {
		return nil, err
	}
	name, err := cstring(service)
	if err != nil {
		return nil, err
	}
	// A NULL target queue delivers events to the default target queue; flags 0
	// looks the service up in the caller's (per-user) launchd domain.
	obj, _, _ := syscall_syscall6X(lib.connectionCreateMachService, uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0)
	runtime.KeepAlive(name)
	if obj == 0 {
		return nil, fmt.Errorf("xpc_connection_create_mach_service(%s) failed", service)
	}
	syscall_syscall6X(lib.connectionSetEventHandler, obj, uintptr(unsafe.Pointer(&noopBlock)), 0, 0, 0, 0)
	lib.call(lib.connectionResume, obj)
	return &Conn{lib: lib, service: service, obj: obj}, nil
}

// Close cancels and releases the connection. Requests still in flight fail
// with a *ConnectionError.
func (c *Conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.obj != 0 {
		c.lib.call(c.lib.connectionCancel, c.obj)
		c.lib.call(c.lib.release, c.obj)
		c.obj = 0
	}
	return nil
}

// Send sends msg and waits for the reply. The caller must Close the returned
// dictionary. XPC-level failures are returned as *ConnectionError.
//
// libxpc offers no way to abort a synchronous send, so when ctx is done Send
// returns ctx.Err() right away and the reply, once it arrives, is discarded.
func (c *Conn) Send(ctx context.Context, msg *Dictionary) (*Dictionary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lib := c.lib
	c.mu.Lock()
	conn := c.obj
	if conn == 0 {
		c.mu.Unlock()
		return nil, fmt.Errorf("xpc connection to %s is closed", c.service)
	}
	// Keep both objects alive while the send runs on its own goroutine, even
	// if the caller closes them after an early return. The goroutine only
	// uses these copies: closing the wrappers clears their fields.
	obj := msg.obj
	if obj == 0 {
		c.mu.Unlock()
		return nil, fmt.Errorf("xpc connection to %s: message is closed", c.service)
	}
	lib.call(lib.retain, conn)
	lib.call(lib.retain, obj)
	c.mu.Unlock()

	replies := make(chan uintptr, 1)
	go func() {
		reply := lib.call(lib.connectionSendMessageWithReplySync, conn, obj)
		lib.call(lib.release, obj)
		lib.call(lib.release, conn)
		replies <- reply
	}()

	select {
	case reply := <-replies:
		return c.wrapReply(reply)
	case <-ctx.Done():
		go func() {
			if reply := <-replies; reply != 0 {
				lib.call(lib.release, reply)
			}
		}()
		return nil, ctx.Err()
	}
}

func (c *Conn) wrapReply(reply uintptr) (*Dictionary, error) {
	lib := c.lib
	if reply == 0 {
		return nil, fmt.Errorf("xpc connection to %s: no reply", c.service)
	}
	switch lib.call(lib.getType, reply) {
	case lib.typeDictionary:
		return &Dictionary{lib: lib, obj: reply}, nil
	case lib.typeError:
		// XPC error objects are dictionaries carrying XPC_ERROR_KEY_DESCRIPTION.
		d := &Dictionary{lib: lib, obj: reply}
		desc, _ := d.String(xpcErrorKeyDescription)
		d.Close()
		if desc == "" {
			desc = "unknown error"
		}
		return nil, &ConnectionError{Service: c.service, Description: desc}
	default:
		lib.call(lib.release, reply)
		return nil, fmt.Errorf("xpc connection to %s: unexpected reply object type", c.service)
	}
}
