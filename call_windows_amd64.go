// This file implements Call/CallFloat on windows/amd64, whose Win64 ABI is
// positional: each of the first four argument slots is an integer or vector
// register chosen by that slot's type, and later slots are on the stack. That
// cannot be described by the separate-register-file shape [CallN] uses, so CallN
// is not defined here — [Call] is the portable entry point.
//
// No //go:linkname and no purego coupling on this target. syscall.SyscallN is the
// sanctioned path: the Go runtime's asmstdcall mirrors the first argument slots
// into XMM0-3 per the Win64 convention, so placing a float's bit pattern in its
// positional slot calls the function correctly, and a floating-point result comes
// back in the second result register (XMM0, which asmstdcall stores into r2).

//go:build windows && amd64

package ffi

import "syscall"

// Call calls the C function fn with n positional argument words from args[:n]. Bit
// i of floatMask marks position i as a floating-point bit pattern (a float64 in
// the full word, a float32 in its low 32 bits — see [math.Float32bits]).
//
// On windows/amd64 each argument occupies one positional slot regardless of type;
// the runtime mirrors the first four slots into the vector registers, so the
// floatMask is validated but the argument words are passed through unchanged. It
// returns the first two result registers and, in r3, the Windows last-error code
// (as syscall.SyscallN reports it), and performs no heap allocation.
//
// For a floating-point result use [CallFloat]. The garbage collector does not
// treat a uintptr as a reference: keep any Go pointer passed through
// uintptr(unsafe.Pointer(x)) alive across the call (see the portable [Call] doc on
// the other platforms). fn must be non-zero and n in [0, MaxArgs]; Call panics
// otherwise.
func Call(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, r2, r3 uintptr) {
	return syscallN(fn, n, args, floatMask)
}

// CallFloat is like [Call] but also returns the first floating-point result
// register's bits, for C functions that return a float32 or float64. On
// windows/amd64 the FP result is delivered in the second result register. Decode a
// float64 result with [math.Float64frombits](rf1); a float32 result with
// [math.Float32frombits](uint32(rf1)).
func CallFloat(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, rf1 uintptr) {
	r1, rf1, _ = syscallN(fn, n, args, floatMask)
	return
}

// syscallN validates arguments and invokes syscall.SyscallN with the positional
// argument words. r2 is the second result register, which holds the FP return.
func syscallN(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, r2, r3 uintptr) {
	if fn == 0 {
		panic("ffi: fn is zero")
	}
	if args == nil {
		panic("ffi: Call with nil arguments")
	}
	if n < 0 || n > MaxArgs {
		panic("ffi: n out of range")
	}
	// floatMask must not mark a position past n. It is otherwise unused here: the
	// runtime handles vector-register placement positionally.
	if n < 32 && floatMask>>uint(n) != 0 {
		panic("ffi: floatMask marks a position beyond n")
	}
	a1, a2, errno := syscall.SyscallN(fn, args[:n]...)
	return a1, a2, uintptr(errno)
}
