// Thin named conveniences over [Call] and [CallFloat] for hand-written call sites,
// where a named wrapper keeps the ABI intent obvious (a trailing float argument).
// They build the positional argument form and float mask, so they are portable
// across every supported platform, including windows/amd64. Generated hot paths
// can call [Call]/[CallFloat] directly with inline fixed arrays.
//
// Each wrapper is a few lines over Call and stays allocation-free.

package ffi

import "math"

// Call0Float32 calls fn(f1) where f1 is a single float32.
func Call0Float32(fn uintptr, f1 float32) (r1, r2, r3 uintptr) {
	var args [MaxArgs]uintptr
	args[0] = uintptr(math.Float32bits(f1))
	return Call(fn, 1, &args, 0b1)
}

// Call0Float64 calls fn(f1) where f1 is a single float64.
func Call0Float64(fn uintptr, f1 float64) (r1, r2, r3 uintptr) {
	var args [MaxArgs]uintptr
	args[0] = uintptr(math.Float64bits(f1))
	return Call(fn, 1, &args, 0b1)
}

// Call4Float32 calls fn(a1, a2, a3, a4, f1) with a trailing float32.
func Call4Float32(fn, a1, a2, a3, a4 uintptr, f1 float32) (r1, r2, r3 uintptr) {
	var args [MaxArgs]uintptr
	args[0], args[1], args[2], args[3] = a1, a2, a3, a4
	args[4] = uintptr(math.Float32bits(f1))
	return Call(fn, 5, &args, 1<<4)
}

// Call8Float32 calls fn(a1..a8, f1) with a trailing float32.
func Call8Float32(fn, a1, a2, a3, a4, a5, a6, a7, a8 uintptr, f1 float32) (r1, r2, r3 uintptr) {
	var args [MaxArgs]uintptr
	args[0], args[1], args[2], args[3] = a1, a2, a3, a4
	args[4], args[5], args[6], args[7] = a5, a6, a7, a8
	args[8] = uintptr(math.Float32bits(f1))
	return Call(fn, 9, &args, 1<<8)
}
