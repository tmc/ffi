// Package callsites exercises ffivet: each ffi call either keeps its Go-pointer
// arguments alive (no diagnostic) or launders a Go pointer through uintptr without
// keeping it alive (diagnostic). The want-comments are the golden expectations.
package callsites

import (
	"runtime"
	"unsafe"

	"github.com/tmc/ffi"
)

// bad: a Go pointer converted to uintptr and passed to CallN, with nothing keeping
// the pointed-to buffer alive across the call.
func bad() {
	buf := make([]byte, 16)
	var ints [ffi.MaxArgs]uintptr
	var floats [8]uintptr
	ints[0] = uintptr(unsafe.Pointer(&buf[0])) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.CallN(1, &ints, &floats, 0)
}

// bad2: laundered pointer built inline in the call argument itself.
func bad2(p *int) {
	var ints [ffi.MaxArgs]uintptr
	var floats [8]uintptr
	ints[3] = uintptr(unsafe.Pointer(p)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.CallN(2, &ints, &floats, 0)
}

// keepalive: the same laundering, but runtime.KeepAlive holds the buffer live for
// the duration of the call. No diagnostic.
func keepalive() {
	buf := make([]byte, 16)
	var ints [ffi.MaxArgs]uintptr
	var floats [8]uintptr
	ints[0] = uintptr(unsafe.Pointer(&buf[0]))
	ffi.CallN(1, &ints, &floats, 0)
	runtime.KeepAlive(buf)
}

// pinned: a runtime.Pinner pins the buffer. No diagnostic.
func pinned() {
	var p runtime.Pinner
	buf := make([]byte, 16)
	p.Pin(&buf[0])
	var ints [ffi.MaxArgs]uintptr
	var floats [8]uintptr
	ints[0] = uintptr(unsafe.Pointer(&buf[0]))
	ffi.CallN(1, &ints, &floats, 0)
	p.Unpin()
}

// integersOnly: no pointer laundering at all — plain scalar arguments. No diagnostic.
func integersOnly() {
	var ints [ffi.MaxArgs]uintptr
	var floats [8]uintptr
	ints[0] = 42
	ints[1] = 100
	ffi.CallN(1, &ints, &floats, 0)
}

// cmalloc: the pointer comes from C-allocated memory (modeled as a raw uintptr,
// not a Go pointer laundered through unsafe.Pointer). No diagnostic.
func cmalloc(cPtr uintptr) {
	var ints [ffi.MaxArgs]uintptr
	var floats [8]uintptr
	ints[0] = cPtr
	ffi.CallN(1, &ints, &floats, 0)
}

// wrapperBad: laundered pointer passed through a Call* convenience wrapper.
func wrapperBad(p *float32) {
	ffi.Call4Float32(1, uintptr(unsafe.Pointer(p)), 0, 0, 0, 1.5) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
}

// floatBad: laundering into a CallNFloat site (the float-result entry point) must
// be flagged just like CallN.
func floatBad(p *byte) {
	var ints [ffi.MaxArgs]uintptr
	var floats [8]uintptr
	ints[0] = uintptr(unsafe.Pointer(p)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.CallNFloat(1, &ints, &floats, 0)
}

// floatGood: same via CallNFloat but with KeepAlive. No diagnostic.
func floatGood(p *byte) {
	var ints [ffi.MaxArgs]uintptr
	var floats [8]uintptr
	ints[0] = uintptr(unsafe.Pointer(p))
	ffi.CallNFloat(1, &ints, &floats, 0)
	runtime.KeepAlive(p)
}

// notFFI is a same-named CallN in another package — must not be flagged.
func notFFI(p *int) {
	other := struct{ CallN func(uintptr, uintptr) }{CallN: func(uintptr, uintptr) {}}
	other.CallN(uintptr(unsafe.Pointer(p)), 0) // no diagnostic: not github.com/tmc/ffi
}
