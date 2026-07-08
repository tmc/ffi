// Package ffi makes zero-allocation, ABI-correct calls to C functions —
// including mixed integer/float signatures — against an unmodified
// github.com/ebitengine/purego. No forked purego, no replace directive.
//
// purego's exported [purego.SyscallN] passes every argument through the integer
// register file, so it cannot correctly call a C function that takes floating-point
// arguments in FP registers (the common case for math libraries). ffi fixes that:
// [CallN] places integer and floating-point arguments in separate register files.
//
// It reuses purego's C-call trampoline via //go:linkname but supplies its own
// argument buffer and sync.Pool, so it never touches purego's internal pool.
// The pieces it reaches:
//
//   - runtime.cgocall — the runtime entry that switches to the g0 stack and calls
//     a C function pointer with the libcCall convention. purego linknames it too.
//   - purego.syscallXABI0 — the address of purego's assembly trampoline
//     (syscallX), which reads a *syscallArgs by field offset and invokes the C
//     function. purego populates this at init from the cgo or fakecgo path, so it
//     is correct under both CGO_ENABLED=1 and =0.
//
// Neither symbol carries a compatibility guarantee. This package is pinned to an
// exact purego version and guarded by abi_guard_test.go, which fails loudly if the
// syscallArgs layout or trampoline contract drifts.
//
// Load and resolve C symbols with purego directly ([purego.Dlopen],
// [purego.Dlsym]); pass the resulting function pointer to [CallN].
//
// # Supported platforms
//
// darwin, freebsd, linux, and netbsd on amd64, arm64, loong64, riscv64, and s390x.
// Windows, 386, arm, and ppc64le are not supported.

//go:build !386 && !arm && !ppc64le && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"sync"
	"unsafe"

	_ "github.com/ebitengine/purego" // run purego init so syscallXABI0 is populated
)

// syscallArgs mirrors purego.syscallArgs field-for-field. purego's syscallX
// assembly trampoline reads these fields by offset, so the layout must match
// exactly. abi_guard_test.go asserts the size.
type syscallArgs struct {
	fn, a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11, a12, a13, a14, a15                uintptr
	a16, a17, a18, a19, a20, a21, a22, a23, a24, a25, a26, a27, a28, a29, a30, a31, a32 uintptr
	f1, f2, f3, f4, f5, f6, f7, f8                                                      uintptr
	arm64_r8                                                                            uintptr
}

// MaxArgs is the maximum number of integer arguments [CallN] accepts.
const MaxArgs = 32

const maxArgs = MaxArgs

//go:linkname runtime_cgocall runtime.cgocall
func runtime_cgocall(fn uintptr, arg unsafe.Pointer) int32

//go:linkname syscallXABI0 github.com/ebitengine/purego.syscallXABI0
var syscallXABI0 uintptr

// argsPool recycles *syscallArgs. Unlike purego's pool, it holds OUR type, so we
// control Get/Put and stay allocation-free.
var argsPool = sync.Pool{New: func() any { return new(syscallArgs) }}

// CallN calls the C function fn with integer arguments from ints and
// floating-point argument bit patterns from floats (a float64 in the full word, a
// float32 in the low 32 bits on the little-endian targets), passing them in
// separate register files so mixed int/float signatures are called correctly. It
// returns the first three integer result registers (r3 is errno only on the OS and
// cgo configurations that provide it) and performs no heap allocation. r8 is the
// arm64 AAPCS indirect-result pointer for large struct returns; pass 0 otherwise.
//
// fn must be non-zero and ints and floats must be non-nil; CallN panics
// otherwise. Generated callers always pass non-nil fixed arrays.
func CallN(fn uintptr, ints *[MaxArgs]uintptr, floats *[8]uintptr, r8 uintptr) (r1, r2, r3 uintptr) {
	if fn == 0 {
		panic("ffi: fn is zero")
	}
	if ints == nil {
		panic("ffi: CallN called with nil integer arguments")
	}
	if floats == nil {
		panic("ffi: CallN called with nil floating-point arguments")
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
	r1, r2, r3 = s.a1, s.a2, s.a3
	argsPool.Put(s)
	return
}
