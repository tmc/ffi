// Package ffi is a minimal stand-in for github.com/tmc/ffi used by the ffivet
// analysistest fixtures. Only the exported call surface and its import path
// matter; the bodies are irrelevant to the analyzer.
package ffi

const MaxArgs = 32

func CallN(fn uintptr, ints *[MaxArgs]uintptr, floats *[8]uintptr, r8 uintptr) (r1, r2, r3 uintptr) {
	return 0, 0, 0
}

func CallNFloat(fn uintptr, ints *[MaxArgs]uintptr, floats *[8]uintptr, r8 uintptr) (r1, r2, rf1 uintptr) {
	return 0, 0, 0
}

func Call0Float32(fn uintptr, f1 float32) (r1, r2, r3 uintptr) { return 0, 0, 0 }

func Call4Float32(fn, a1, a2, a3, a4 uintptr, f1 float32) (r1, r2, r3 uintptr) { return 0, 0, 0 }
