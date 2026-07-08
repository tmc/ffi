// This file implements Call/CallFloat/CallN on the trampoline platforms: the ABIs
// that pass integer and floating-point arguments in separate register files and
// that ffi reaches through purego's syscallX trampoline via //go:linkname. That is
// every supported target except windows/amd64, whose positional Win64 ABI is
// implemented in call_windows_amd64.go.

//go:build ((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || (windows && arm64)

package ffi

import (
	"sync"
	"unsafe"

	_ "github.com/ebitengine/purego" // run purego init so syscallXABI0 is populated
)

// syscallArgs mirrors purego.syscallArgs field-for-field. purego's syscallX
// assembly trampoline reads these fields by offset, so the layout must match
// exactly. abi_layout_test.go asserts the size and the region offsets.
type syscallArgs struct {
	fn, a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11, a12, a13, a14, a15                uintptr
	a16, a17, a18, a19, a20, a21, a22, a23, a24, a25, a26, a27, a28, a29, a30, a31, a32 uintptr
	f1, f2, f3, f4, f5, f6, f7, f8                                                      uintptr
	arm64_r8                                                                            uintptr
}

//go:linkname runtime_cgocall runtime.cgocall
func runtime_cgocall(fn uintptr, arg unsafe.Pointer) int32

//go:linkname syscallXABI0 github.com/ebitengine/purego.syscallXABI0
var syscallXABI0 uintptr

// argsPool recycles *syscallArgs. Unlike purego's pool, it holds OUR type, so we
// control Get/Put and stay allocation-free.
var argsPool = sync.Pool{New: func() any { return new(syscallArgs) }}

// call is the single marshalling core. It fills a pooled shadow struct, invokes
// purego's trampoline, and returns the first two integer result registers, the
// errno slot, and the first floating-point result register. Every public entry
// point on these platforms is a thin wrapper over it, so the ABI-critical struct
// literal lives in one place.
func call(fn uintptr, ints *[MaxArgs]uintptr, floats *[8]uintptr, r8 uintptr) (r1, r2, r3, rf1 uintptr) {
	if fn == 0 {
		panic("ffi: fn is zero")
	}
	if ints == nil {
		panic("ffi: call with nil integer arguments")
	}
	if floats == nil {
		panic("ffi: call with nil floating-point arguments")
	}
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

// route splits n positional argument words from args into the integer and
// floating-point register files by floatMask, then calls the trampoline. Position
// i is a floating-point bit pattern when bit i of floatMask is set. On these ABIs
// integer and float positions consume independent registers, so each file is
// packed densely in position order.
func route(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, r2, r3, rf1 uintptr) {
	if n < 0 || n > MaxArgs {
		panic("ffi: n out of range")
	}
	var ints [MaxArgs]uintptr
	var floats [8]uintptr
	ni, nf := 0, 0
	for i := 0; i < n; i++ {
		if floatMask&(1<<uint(i)) != 0 {
			if nf == len(floats) {
				panic("ffi: more than 8 floating-point arguments")
			}
			floats[nf] = args[i]
			nf++
		} else {
			ints[ni] = args[i]
			ni++
		}
	}
	return call(fn, &ints, &floats, 0)
}

// Call calls the C function fn with n positional argument words taken from
// args[:n]. Bit i of floatMask marks position i as a floating-point bit pattern (a
// float64 in the full word, a float32 in its low 32 bits — see [math.Float32bits]);
// the other positions are integer or pointer words. It returns the first two
// integer result registers and the errno slot, and performs no heap allocation.
//
// For a C function that returns a floating-point value, use [CallFloat]. r3 holds
// errno only on darwin; elsewhere it is unspecified — do not read it as errno.
//
// The garbage collector does not treat a uintptr as a reference. If an argument is
// a Go pointer laundered through uintptr(unsafe.Pointer(x)), the caller must keep x
// alive across the call (with [runtime.KeepAlive] or a pinned [runtime.Pinner]);
// otherwise the GC may move or free it mid-call. Pointers into C memory need no
// such care. The ffivet analyzer (cmd/ffivet) flags violations.
//
// fn must be non-zero and n must be in [0, MaxArgs]; Call panics otherwise.
func Call(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, r2, r3 uintptr) {
	if args == nil {
		panic("ffi: Call with nil arguments")
	}
	r1, r2, r3, _ = route(fn, n, args, floatMask)
	return
}

// CallFloat is like [Call] but also returns the first floating-point result
// register's bits, for C functions that return a float32 or float64. Decode a
// float64 result with [math.Float64frombits](rf1); a float32 result with
// [math.Float32frombits](uint32(rf1)). r1 is still returned for functions that set
// both. The same pointer-liveness contract as [Call] applies.
func CallFloat(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, rf1 uintptr) {
	if args == nil {
		panic("ffi: CallFloat with nil arguments")
	}
	r1, _, _, rf1 = route(fn, n, args, floatMask)
	return
}

// CallN calls the C function fn with integer arguments from ints and
// floating-point argument bit patterns from floats, in separate register files. It
// is a convenience for these ABIs' register-file shape; [Call] is the portable
// entry point. A float64 is the full word of a floats entry; a float32 is its low
// 32 bits. It returns the first two integer result registers and the errno slot
// (darwin only), and performs no heap allocation.
//
// For a floating-point result use [CallNFloat]. r8 is the arm64 AAPCS
// indirect-result pointer for large struct returns; pass 0 otherwise. The same
// pointer-liveness contract as [Call] applies.
//
// fn must be non-zero and ints and floats must be non-nil; CallN panics otherwise.
//
// CallN is not available on windows/amd64, whose positional ABI cannot be
// expressed as separate register files; use [Call] for portable code.
func CallN(fn uintptr, ints *[MaxArgs]uintptr, floats *[8]uintptr, r8 uintptr) (r1, r2, r3 uintptr) {
	r1, r2, r3, _ = call(fn, ints, floats, r8)
	return
}

// CallNFloat is like [CallN] but also returns the first floating-point result
// register's bits. Decode a float64 result with [math.Float64frombits](rf1); a
// float32 result with [math.Float32frombits](uint32(rf1)).
func CallNFloat(fn uintptr, ints *[MaxArgs]uintptr, floats *[8]uintptr, r8 uintptr) (r1, r2, rf1 uintptr) {
	r1, r2, _, rf1 = call(fn, ints, floats, r8)
	return
}
