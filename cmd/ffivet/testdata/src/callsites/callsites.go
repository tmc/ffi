// Package callsites exercises ffivet: each ffi call either keeps its Go-pointer
// arguments alive (no diagnostic) or launders a Go pointer through uintptr without
// keeping it alive (diagnostic). The want-comments are the golden expectations.
package callsites

import (
	"runtime"
	"unsafe"

	"github.com/tmc/ffi"
)

// bad: a Go pointer converted to uintptr and passed to Call, with nothing keeping
// the pointed-to buffer alive across the call.
func bad() {
	buf := make([]byte, 16)
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(&buf[0])) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.Call(1, 1, &ints, 0)
}

// bad2: laundered pointer built inline in the call argument itself.
func bad2(p *int) {
	var ints [ffi.MaxArgs]uintptr
	ints[3] = uintptr(unsafe.Pointer(p)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.Call(2, 2, &ints, 0)
}

// keepalive: the same laundering, but runtime.KeepAlive holds the buffer live for
// the duration of the call. No diagnostic.
func keepalive() {
	buf := make([]byte, 16)
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(&buf[0]))
	ffi.Call(1, 1, &ints, 0)
	runtime.KeepAlive(buf)
}

// pinned: a runtime.Pinner pins the buffer. No diagnostic.
func pinned() {
	var p runtime.Pinner
	buf := make([]byte, 16)
	p.Pin(&buf[0])
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(&buf[0]))
	ffi.Call(1, 1, &ints, 0)
	p.Unpin()
}

// integersOnly: no pointer laundering at all — plain scalar arguments. No diagnostic.
func integersOnly() {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = 42
	ints[1] = 100
	ffi.Call(1, 1, &ints, 0)
}

// cmalloc: the pointer comes from C-allocated memory (modeled as a raw uintptr,
// not a Go pointer laundered through unsafe.Pointer). No diagnostic.
func cmalloc(cPtr uintptr) {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = cPtr
	ffi.Call(1, 1, &ints, 0)
}

// wrapperBad: laundered pointer passed through a Call* convenience wrapper.
func wrapperBad(p *float32) {
	ffi.Call(1, 1, &[ffi.MaxArgs]uintptr{uintptr(unsafe.Pointer(p))}, 0) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
}

// floatBad: laundering into a CallFloat site (the float-result entry point) must
// be flagged just like Call.
func floatBad(p *byte) {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(p)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.CallFloat(1, 1, &ints, 0)
}

// floatGood: same via CallFloat but with KeepAlive. No diagnostic.
func floatGood(p *byte) {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(p))
	ffi.CallFloat(1, 1, &ints, 0)
	runtime.KeepAlive(p)
}

// keepAliveBeforeCall: KeepAlive placed BEFORE the call is a no-op and must not
// suppress the diagnostic (strengthened: order-aware).
func keepAliveBeforeCall(p *byte) {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(p)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	runtime.KeepAlive(p)                 // too early — does not cover the call below
	ffi.Call(1, 1, &ints, 0)
}

// keepAliveWrongVar: KeepAlive(a) does not cover a leaked b (strengthened:
// coverage-aware). a is safe; b must be flagged.
func keepAliveWrongVar(a, b *byte) {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(a))
	ints[1] = uintptr(unsafe.Pointer(b)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.Call(1, 1, &ints, 0)
	runtime.KeepAlive(a) // covers a, not b
}

// bothKept: both pointers kept alive by name. No diagnostic.
func bothKept(a, b *byte) {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(a))
	ints[1] = uintptr(unsafe.Pointer(b))
	ffi.Call(1, 1, &ints, 0)
	runtime.KeepAlive(a)
	runtime.KeepAlive(b)
}

// unsafeAddBad: laundering via pointer arithmetic (unsafe.Add) is still a Go
// pointer and must be flagged (strengthened: more launder forms).
func unsafeAddBad(buf []byte) {
	var ints [ffi.MaxArgs]uintptr
	p := unsafe.Pointer(&buf[0])
	ints[0] = uintptr(unsafe.Add(p, 8)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.Call(1, 1, &ints, 0)
}

// namedUintptrBad: conversion to a named type whose underlying is uintptr also
// launders (strengthened: named-uintptr conversion).
type word uintptr

func namedUintptrBad(p *byte) {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(word(unsafe.Pointer(p))) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.Call(1, 1, &ints, 0)
}

// cAddress: unsafe.Pointer wrapping a raw uintptr (a C address) is NOT Go memory
// and must not be flagged.
func cAddress(cptr uintptr) {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(cptr)) //nolint:govet // round-trip of a C address
	ffi.Call(1, 1, &ints, 0)
}

// deferKept: a defer'd KeepAlive runs at function return, after the call. It is a
// correct, idiomatic keep-alive and must not be flagged, even though its source
// position is before the call.
func deferKept(p *byte) {
	defer runtime.KeepAlive(p)
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(p))
	ffi.Call(1, 1, &ints, 0)
}

// deferWrongVar: a defer'd KeepAlive(a) does not cover a leaked b (coverage still
// applies to deferred guards).
func deferWrongVar(a, b *byte) {
	defer runtime.KeepAlive(a)
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(a))
	ints[1] = uintptr(unsafe.Pointer(b)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.Call(1, 1, &ints, 0)
}

// notFFI is a same-named CallN in another package — must not be flagged.
func notFFI(p *int) {
	other := struct{ CallN func(uintptr, uintptr) }{CallN: func(uintptr, uintptr) {}}
	other.CallN(uintptr(unsafe.Pointer(p)), 0) // no diagnostic: not github.com/tmc/ffi
}

// enclosingEscapes: //go:uintptrescapes on the ENCLOSING function does not
// protect this body. The directive acts at calls TO the marked function — the
// compiler pins a pointer converted to uintptr in the marked function's argument
// list at each of its callers (cmd/compile/internal/escape.rewriteArgument reads
// the pragma from the callee) — and does nothing for the calls the function
// makes. ffi.Call does not pin, so the laundering still needs a guard.
//
//go:uintptrescapes
func enclosingEscapes(p *byte) {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(p)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	ffi.Call(1, 1, &ints, 0)
}

// enclosingEscapesGuarded: the same body made sound the ordinary way, with a
// post-call KeepAlive; the enclosing directive is irrelevant either way. No
// diagnostic.
//
//go:uintptrescapes
func enclosingEscapesGuarded(p *byte) {
	var ints [ffi.MaxArgs]uintptr
	ints[0] = uintptr(unsafe.Pointer(p))
	ffi.Call(1, 1, &ints, 0)
	runtime.KeepAlive(p)
}
