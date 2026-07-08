// Package ffi is a minimal stand-in for github.com/tmc/ffi used by the ffivet
// analysistest fixtures. Only the exported call surface and its import path
// matter; the bodies are irrelevant to the analyzer.
package ffi

const MaxArgs = 32

func Call(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, r2, r3 uintptr) {
	return 0, 0, 0
}

func CallFloat(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, rf1 uintptr) {
	return 0, 0
}
