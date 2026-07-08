// Thin named conveniences over [CallN] for hand-written call sites, where a named
// wrapper keeps the ABI intent obvious (a trailing float32/float64 argument).
// Generated hot paths can call [CallN] directly with inline fixed arrays.
//
// Each wrapper is a few lines over CallN and stays allocation-free.

//go:build !386 && !arm && !ppc64le && (darwin || freebsd || linux || netbsd)

package ffi

import "math"

// Call0Float32 calls fn(f1) where f1 is a single trailing float32.
func Call0Float32(fn uintptr, f1 float32) (r1, r2, r3 uintptr) {
	var ints [MaxArgs]uintptr
	var floats [8]uintptr
	floats[0] = uintptr(math.Float32bits(f1))
	return CallN(fn, &ints, &floats, 0)
}

// Call0Float64 calls fn(f1) where f1 is a single trailing float64.
func Call0Float64(fn uintptr, f1 float64) (r1, r2, r3 uintptr) {
	var ints [MaxArgs]uintptr
	var floats [8]uintptr
	floats[0] = uintptr(math.Float64bits(f1))
	return CallN(fn, &ints, &floats, 0)
}

// Call4Float32 calls fn(a1, a2, a3, a4, f1) with a trailing float32.
func Call4Float32(fn, a1, a2, a3, a4 uintptr, f1 float32) (r1, r2, r3 uintptr) {
	var ints [MaxArgs]uintptr
	ints[0], ints[1], ints[2], ints[3] = a1, a2, a3, a4
	var floats [8]uintptr
	floats[0] = uintptr(math.Float32bits(f1))
	return CallN(fn, &ints, &floats, 0)
}

// Call8Float32 calls fn(a1..a8, f1) with a trailing float32.
func Call8Float32(fn, a1, a2, a3, a4, a5, a6, a7, a8 uintptr, f1 float32) (r1, r2, r3 uintptr) {
	var ints [MaxArgs]uintptr
	ints[0], ints[1], ints[2], ints[3] = a1, a2, a3, a4
	ints[4], ints[5], ints[6], ints[7] = a5, a6, a7, a8
	var floats [8]uintptr
	floats[0] = uintptr(math.Float32bits(f1))
	return CallN(fn, &ints, &floats, 0)
}
