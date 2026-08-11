// Package opaqueargs is a self-contained ffivet testdata fixture for -opaque-args,
// modeling the shape that defeats the intraprocedural laundering check entirely.
//
// This is NOT the variadicforwarder shape. There the laundering and the ffi call sit
// in the same frame, so the ordinary check applies and reports. Here the conversion
// happens in one function, the result travels as a []uintptr, and the call happens in
// another — nothing in either frame looks like a leak, and ffivet exits 0 having
// checked none of the call sites.
//
// Adapted from real tmc/apple source:
//   - the func-typed var target : objc/objc.gen.go:420  (var msgSend1 func(...) uintptr)
//   - populated by RegisterFunc : objc/objc.gen.go:443
//   - the laundering            : objc/objc.gen.go:372  (case unsafe.Pointer: uargs[i] = uintptr(v))
//   - the call                  : objc/objc.gen.go:387  (msgSend1(uintptr(id), uintptr(sel), args[0]))
//
// Run: ffivet -pkg <this> -funcs msgSend1,msgSend2 -opaque-args
package opaqueargs

import (
	"runtime"
	"unsafe"
)

// msgSend1 and msgSend2 are the call entry points, declared as function-typed
// package-level variables rather than as functions. purego.RegisterFunc populates
// them at init. ffivet must treat a call through one of these as an ffi call; before
// -opaque-args landed it accepted only *types.Func and could not match them at all,
// so naming them in -funcs found nothing and exited 0.
var (
	msgSend1 func(id, sel, a1 uintptr) uintptr
	msgSend2 func(id, sel, a1, a2 uintptr) uintptr
)

var objcMsgSendAddr uintptr

// tryFastArgs launders Go pointers into a []uintptr. This function contains no ffi
// call, so ffivet reports nothing here — correctly, since a laundering is only a
// defect relative to a call.
func tryFastArgs(args []any) ([]uintptr, bool) {
	uargs := make([]uintptr, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case uintptr:
			uargs[i] = v
		case unsafe.Pointer:
			uargs[i] = uintptr(v)
		default:
			return nil, false
		}
	}
	return uargs, true
}

// ID and SEL are named handle types, as in objc, so the call site converts them.
// Those conversions are visible provenance and must not be reported — only the
// slice elements are opaque.
type (
	ID  uintptr
	SEL uintptr
)

// fastSend is where the call happens, one frame removed from the laundering. Each
// args[i] is a slice element whose provenance is in tryFastArgs' frame, so the
// ordinary check cannot see it and -opaque-args must say so.
func fastSend(id ID, sel SEL, args []uintptr) uintptr {
	switch len(args) {
	case 1:
		return msgSend1(uintptr(id), uintptr(sel), args[0]) // want `provenance is not visible in this frame \(a slice or array element\)`
	case 2:
		return msgSend2(uintptr(id), uintptr(sel), args[0], args[1]) // want `\(a slice or array element\)` `\(a slice or array element\)`
	}
	return 0
}

// Send composes the two. The KeepAlive here is real — tmc/apple has it, and removing
// it fails a test there — but it does not make the call sites above checkable.
func Send(id ID, sel SEL, args []any) uintptr {
	if uargs, ok := tryFastArgs(args); ok {
		rv := fastSend(id, sel, uargs)
		runtime.KeepAlive(args)
		return rv
	}
	return 0
}

// viaHelper is the canary shape C41B2B27 found missed in both modes: the conversion
// is one call deep, so the laundering check sees no conversion in this frame.
func viaHelper(p *int64) uintptr {
	return msgSend1(objcMsgSendAddr, 0, launder(p)) // want `\(a call result\)`
}

func launder(p *int64) uintptr { return uintptr(unsafe.Pointer(p)) }

// forwarded takes an already-laundered uintptr from its caller. Nothing in this frame
// can tell whether a1 is a Go pointer.
func forwarded(id, sel, a1 uintptr) uintptr {
	return msgSend1(id, sel, a1) // want `\(a parameter or captured variable\)` `\(a parameter or captured variable\)` `\(a parameter or captured variable\)`
}

// asyncF models purego's RegisterLibFunc shape for libdispatch: the parameters are
// typed unsafe.Pointer, and purego converts to uintptr inside its own generated
// closure. No conversion appears in consumer source at all, so the laundering check
// has nothing to match — a distinct position from the uintptr cases above.
//
// Adapted from tmc/apple dispatch/functions.gen.go:116 and gcd.gen.go:616.
var asyncF func(queue uintptr, context unsafe.Pointer, work unsafe.Pointer)

// storeWork hands libdispatch a Go heap address whose only reference is a map entry
// the trampoline deletes when the handler fires. The hazard outlives the call, so no
// post-call guard can discharge it.
func storeWork() unsafe.Pointer { return unsafe.Pointer(new(uintptr)) }

func dispatchAsync(queue uintptr, trampoline unsafe.Pointer) {
	asyncF(queue, storeWork(), trampoline) // want `uintptr whose provenance is not visible in this frame \(a parameter or captured variable\)` `unsafe.Pointer whose provenance is not visible in this frame \(a call result\)` `unsafe.Pointer whose provenance is not visible in this frame \(a parameter or captured variable\)`
}

// pointerToLocal is the control for the unsafe.Pointer case: taking the address of a
// local is visible provenance in this frame, and must stay silent even though the
// pin and retention questions are equally unanswered there. -opaque-args reports what
// it cannot see, not every hazard that exists.
func pointerToLocal(queue uintptr, trampoline unsafe.Pointer) {
	var token uintptr
	asyncF(queue, unsafe.Pointer(&token), trampoline) // want `uintptr whose provenance is not visible in this frame \(a parameter or captured variable\)` `unsafe.Pointer whose provenance is not visible in this frame \(a parameter or captured variable\)`
}

// ---------------------------------------------------------------------------
// Controls. Every one of these must stay silent under -opaque-args, or the flag is
// noise rather than a coverage statement.

// inFrameLaundering is the case the ORDINARY check already covers: conversion and
// call in one frame, discharged with a Pinner. -opaque-args must not double-report a
// site that is both visible and correct.
func inFrameLaundering(buf []byte) uintptr {
	var pin runtime.Pinner
	pin.Pin(&buf[0])
	defer pin.Unpin()
	return msgSend1(objcMsgSendAddr, 0, uintptr(unsafe.Pointer(&buf[0])))
}

// handleConversion converts a non-pointer handle in this frame. Recursing through the
// conversion to its operand would report this, which is what reported all six of
// rdma's production sites during development.
type queueHandle uintptr

func handleConversion(q queueHandle, n int) uintptr {
	return msgSend2(objcMsgSendAddr, 0, uintptr(q), uintptr(n))
}

// fieldAndLocal pass a stored symbol address by field selector and by local. Both are
// how a funnel names a function pointer; treating them as opaque buries the findings.
type poller struct{ fnPtr uintptr }

func (p poller) call(x int) uintptr {
	local := objcMsgSendAddr
	_ = local
	return msgSend2(p.fnPtr, 0, uintptr(x), local)
}
