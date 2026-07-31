// Package ejectedfunnel models a consumer's ejected copy of the bridge: it declares
// the Call funnel itself and does not import github.com/tmc/ffi, because ffi-eject
// repoints the import to the consumer's own path.
//
// It is analyzed with the analyzer's DEFAULT flags — no -pkg, no -funcs — and that
// is the whole point of the fixture. The default -pkg is github.com/tmc/ffi, an
// import path an ejected tree never has, so every package in such a tree used to be
// skipped: ffivet exited 0 having examined nothing, and a consumer running the
// documented invocation got a green that meant "no packages matched", which is
// indistinguishable from "no bugs found".
package ejectedfunnel

import (
	"runtime"
	"unsafe"
)

// MaxArgs mirrors upstream's. The funnel's signature is what identifies this package
// as an ejected copy, so it is kept identical to call_funnel.go's.
const MaxArgs = 15

// Call is the ejected funnel. Upstream declares it with an assembly body; here the
// declaration alone carries the signature, which is all the detection reads.
func Call(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, r2, r3 uintptr)

// laundered passes the address of a stack-resident buffer through the funnel with
// nothing keeping it alive across the call.
func laundered(fn uintptr) uintptr {
	var buf [8]byte
	var args [MaxArgs]uintptr
	args[0] = uintptr(unsafe.Pointer(&buf[0])) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	r1, _, _ := Call(fn, 1, &args, 0)
	return r1
}

// pinned is the same call done correctly, and must stay clean.
func pinned(fn uintptr) uintptr {
	var buf [8]byte
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(&buf[0])
	var args [MaxArgs]uintptr
	args[0] = uintptr(unsafe.Pointer(&buf[0]))
	r1, _, _ := Call(fn, 1, &args, 0)
	return r1
}
