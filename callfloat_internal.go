// SPDX-License-Identifier: Apache-2.0

//go:build !386 && !arm && !ppc64le && (darwin || freebsd || linux || netbsd)

package ffi

import "unsafe"

// callNFloatResult is like CallN but also returns the first floating-point result
// register bits. It is unexported: callers consume integer results today, so the
// public CallN returns only those. The float result is exercised by the guard
// suite to detect an accidental FP-result clobber if a future caller needs it.
func callNFloatResult(fn uintptr, ints *[MaxArgs]uintptr, floats *[8]uintptr, r8 uintptr) (r1, r2, r3, rf1 uintptr) {
	s := argsPool.Get().(*syscallArgs)
	*s = syscallArgs{
		fn: fn,
		a1: ints[0], a2: ints[1], a3: ints[2], a4: ints[3],
		a5: ints[4], a6: ints[5], a7: ints[6], a8: ints[7],
		a9: ints[8], a10: ints[9], a11: ints[10], a12: ints[11],
		a13: ints[12], a14: ints[13], a15: ints[14], a16: ints[15],
		a17: ints[16], a18: ints[17], a19: ints[18], a20: ints[19],
		a21: ints[20], a22: ints[21], a23: ints[22], a24: ints[23],
		a25: ints[24], a26: ints[25], a27: ints[26], a28: ints[27],
		a29: ints[28], a30: ints[29], a31: ints[30], a32: ints[31],
		f1: floats[0], f2: floats[1], f3: floats[2], f4: floats[3],
		f5: floats[4], f6: floats[5], f7: floats[6], f8: floats[7],
		arm64_r8: r8,
	}
	runtime_cgocall(syscallXABI0, unsafe.Pointer(s))
	r1, r2, r3, rf1 = s.a1, s.a2, s.a3, s.f1
	argsPool.Put(s)
	return
}
