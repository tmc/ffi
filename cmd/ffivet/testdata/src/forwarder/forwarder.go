// Package forwarder models the mlx-go //go:noescape-forwarder pinning contract as a
// self-contained ffivet fixture. It is checked with -funcs=FastSliceU
// -target-pins=false: the //go:noescape forwarder does NOT pin at the target, so the
// obligation must be discharged by the caller — a runtime.KeepAlive across the call
// (rule c) — or the site is flagged.
//
// Adapted from real mlx-go source (internal/mlxc/fastfunc_compat.go and
// mlx/ops_slice_fast.go); imports are neutralized for the testdata sandbox, so the
// launder and pin shapes are what matter, not the identifiers. The want-comments use
// the analyzer's actual diagnostic prefix.
package forwarder

import (
	"runtime"
	"unsafe"
)

// F1 — the //go:noescape forwarder is NOT a flag site. fastSliceImpl forwards
// already-uintptr params (start/stop/strides arrive bare), so there is no
// unsafe.Pointer conversion in this frame to flag. It converts res in-frame, but
// that conversion feeds _fast_slice, which is not a configured target, so it is not
// examined. Nothing to report here.

//go:uintptrescapes
func fastSlice(res, a, start, startLen, stop, stopLen, strides, stridesLen, s uintptr) int32

func fastSliceImpl(res *Array, a, start, startLen, stop, stopLen, strides, stridesLen, s uintptr) int32 {
	return fastSlice(uintptr(unsafe.Pointer(res)), a,
		start, startLen, stop, stopLen, strides, stridesLen, s)
}

// FastSliceU is the //go:noescape entry point ffivet is pointed at. It does not pin
// its pointer arguments, so a caller that launders a Go pointer into it must keep the
// backing object alive across the call.
//
//go:noescape
func FastSliceU(slot *Array, a, start, startLen, stop, stopLen, strides, stridesLen, s uintptr) int32

// F2 — CORRECT caller: converts &buf[0] at the FastSliceU call and keeps &buf alive
// after it. FastSliceU is //go:noescape, so the KeepAlive is load-bearing; ffivet
// must recognize it satisfies the obligation (rule c). No diagnostic.
func Slice2D(a *Array, startBuf, stopBuf, stridesBuf [2]int32, streamPtr uintptr) *Array {
	slot := cresSlotGet()
	FastSliceU(slot, uintptr(a.Ptr()),
		uintptr(unsafe.Pointer(&startBuf[0])), 2,
		uintptr(unsafe.Pointer(&stopBuf[0])), 2,
		uintptr(unsafe.Pointer(&stridesBuf[0])), 2, streamPtr)
	cRes := *slot
	runtime.KeepAlive(&startBuf)
	runtime.KeepAlive(&stopBuf)
	runtime.KeepAlive(&stridesBuf)
	return newArray(cRes)
}

// F3 — BROKEN caller: the same launderings with no KeepAlive. This is the M3-fatal
// shape — the index buffers' sole reference is the laundered uintptr, the
// //go:noescape forwarder does not pin, and the GC may reclaim them mid-call. Each
// of the three launderings must be flagged.
func Slice2DBroken(a *Array, startBuf, stopBuf, stridesBuf [2]int32, streamPtr uintptr) *Array {
	slot := cresSlotGet()
	FastSliceU(slot, uintptr(a.Ptr()),
		uintptr(unsafe.Pointer(&startBuf[0])), 2, // want `Go pointer passed to ffi call as uintptr without keeping it alive`
		uintptr(unsafe.Pointer(&stopBuf[0])), 2, // want `Go pointer passed to ffi call as uintptr without keeping it alive`
		uintptr(unsafe.Pointer(&stridesBuf[0])), 2, streamPtr) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	cRes := *slot
	// No KeepAlive of the index buffers — the leak.
	return newArray(cRes)
}

// F4 — false-positive traps: a.Ptr() is a C-owned handle (not a Go pointer alias),
// and the lengths and stream handle are plain integers. None require a Go pin, so
// none may be flagged.
func nonPointerArgs(a *Array, streamPtr uintptr) int32 {
	slot := cresSlotGet()
	return FastSliceU(slot, uintptr(a.Ptr()),
		0, 0, 0, 0, 0, 0, streamPtr)
}

// F5 — the sharp case the C-handle exemption must NOT swallow: the operand is a call
// result, but noescapeArray returns *Array (a Go pointer), so
// unsafe.Pointer(noescapeArray(a)) is a conversion of a Go pointer and must still be
// flagged. The exemption keys on the operand being already unsafe.Pointer-typed, not
// on "is it a call", so this stays in the flag bucket.
func goPointerFromCall(a *Array, streamPtr uintptr) int32 {
	slot := cresSlotGet()
	return FastSliceU(slot,
		uintptr(unsafe.Pointer(noescapeArray(a))), // want `Go pointer passed to ffi call as uintptr without keeping it alive`
		0, 0, 0, 0, 0, 0, streamPtr)
}

// noescapeArray returns a *Array (a Go pointer), not an unsafe.Pointer — so a
// conversion of its result is a Go-pointer laundering, unlike a.Ptr().
func noescapeArray(a *Array) *Array { return a }

// Local stubs so the fixture is self-contained.

type Array struct{ ptr unsafe.Pointer }

func (a *Array) Ptr() unsafe.Pointer { return a.ptr }

func cresSlotGet() *Array     { return &Array{} }
func newArray(a Array) *Array { return &a }
