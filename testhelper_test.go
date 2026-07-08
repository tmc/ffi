//go:build !386 && !arm && !ppc64le && (darwin || freebsd || linux || netbsd)

package ffi

import "math"

// callNTest adapts CallN for the guard tests: N integer args, one trailing float.
func callNTest(fn uintptr, ints *[maxArgs]uintptr, f1 float64) (r1, r2, r3 uintptr) {
	var floats [8]uintptr
	floats[0] = uintptr(math.Float64bits(f1))
	return CallN(fn, ints, &floats, 0)
}
