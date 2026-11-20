// dispatch is the ABI trampoline invocation for the funnel: purego's syscallX
// trampoline, reached via //go:linkname. This is the hot path, and it
// carries the entire purego coupling — the syscallArgs layout mirror and the
// syscallXABI0 + runtime.cgocall linknames — guarded by ffitest/abi_guard_test.go
// and abi_layout_test.go. Isolating it here keeps call_funnel.go (validation + the
// Call/CallFloat contract) free of that coupling, in one place for the guards to watch.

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

// runtime_cgocall is deliberately NOT marked //go:noescape. Its arg must escape to
// the heap: purego's trampoline writes the results back into the pointed-to struct,
// and on a Go->C->Go path a nested callback can grow the goroutine stack mid-call,
// which relocates any stack-resident struct — so the trampoline would write to the
// stale address and the post-cgocall read would return garbage (see dispatch). A
// heap address is stable across stack growth; dispatch obtains that storage from a
// pool so steady-state calls do not allocate.
//
//go:linkname runtime_cgocall runtime.cgocall
func runtime_cgocall(fn uintptr, arg unsafe.Pointer) int32

//go:linkname syscallXABI0 github.com/ebitengine/purego.syscallXABI0
var syscallXABI0 uintptr

// syscallArgsPool keeps the trampoline argument block off the Go stack and
// avoids allocating it during a nested callback. An entry remains checked out
// until the C call returns and its result registers have been copied, so a
// reentrant call receives a different entry.
//
// Pooling fixes a downstream nested-callback corruption that fresh heap
// allocation triggers. The runtime-level reason for that difference is not yet
// understood; keep downstream integration tests as behavioral gates.
var syscallArgsPool = sync.Pool{New: func() any { return new(syscallArgs) }}

// cgoReady reports whether runtime.cgocall has a cgo or fakecgo bootstrap.
// Stock purego provides fakecgo under CGO_ENABLED=0, so this is always true.
func cgoReady() bool { return true }

// dispatch is the single marshalling core. It fills a shadow struct with the integer
// and floating-point register files, invokes the trampoline tramp (syscallXABI0 in
// this package), and returns the first two integer result registers, the errno
// slot, and the first floating-point result register. route in call_funnel.go is the only caller, so the ABI-critical
// struct literal lives in one place.
//
// The argument block must stay at a stable address until the trampoline has written
// its results and dispatch has copied them. syscallArgsPool provides heap storage;
// keeping the entry checked out across the result copy prevents a nested call from
// reusing an in-flight block.
func dispatch(tramp, fn uintptr, ints *[MaxArgs]uintptr, floats *[8]uintptr) (r1, r2, r3, rf1 uintptr) {
	s := syscallArgsPool.Get().(*syscallArgs)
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
		arm64_r8: 0,
	}
	runtime_cgocall(tramp, unsafe.Pointer(s))
	r1, r2, r3, rf1 = s.a1, s.a2, s.a3, s.f1
	syscallArgsPool.Put(s)
	return
}
