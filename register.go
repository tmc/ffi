// This file exposes purego's reflection-based calling and callback features
// through ffi, for the C signatures the [Call]/[CallFloat] funnel
// cannot express: struct-by-value arguments and returns, C-to-Go callbacks,
// float-returning and variadic functions with real Go types instead of a
// positional array and float mask.
//
// These wrap purego's PUBLIC, documented API (RegisterFunc, RegisterLibFunc,
// NewCallback) — not the internal syscallX trampoline the funnel linknames — so
// they carry purego's own compatibility guarantee and are outside the abi_guard
// coupling. They are a different performance tier: each [Register] call builds a
// reflect closure, and every call through that closure uses reflection and may
// allocate (for argument marshalling, string copies, and struct returns). Reach
// for [Call]/[CallFloat] on the hot path; reach for these when correctness of a
// rich signature matters more than per-call cost.

//go:build ((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || (windows && (amd64 || arm64))

package ffi

import "github.com/ebitengine/purego"

// Register binds fptr — a pointer to a Go function variable — to the C function
// at address fn, so that calling the Go function calls the C function with each
// argument placed in the register or stack slot the platform C ABI requires. It
// is the typed, reflection-based counterpart to [Call]: use it for signatures the
// positional funnel cannot express — struct-by-value arguments or returns, a
// float32/float64 return, a C callback argument, or Go-typed variadic expansion.
//
// fptr must be a non-nil pointer to a function variable; Register panics
// otherwise, or if the function returns more than one value. The Go signature
// declares the C one — there is no way to verify the two agree, and for struct
// arguments the Go struct must carry the same field padding as the C struct.
// purego's type mapping applies (string<=>char*, float32<=>float, struct<=>struct,
// func<=>C function pointer, []T/unsafe.Pointer/*T=>void*, and so on); see
// [purego.RegisterFunc] for the full table and the string/pointer lifetime rules.
//
// Struct-by-value arguments and returns are supported only on amd64 and arm64
// (every platform ffi targets qualifies). On windows/amd64 a float return travels
// through syscall.SyscallN's second result register, matching ffi's own
// [CallFloat] path there.
//
// Unlike [Call], which is allocation-free in the steady state, calls made through
// the bound function use reflection and allocate per call for the argument
// marshalling.
func Register(fptr any, fn uintptr) {
	purego.RegisterFunc(fptr, fn)
}

// RegisterLib is [Register] over a symbol looked up by name, the typed
// counterpart to resolving with [Sym] and calling with [Call]. It binds fptr to
// the address of name in the library handle (from [Open]). It panics if the
// symbol is not found or if fptr is not a suitable function pointer.
func RegisterLib(fptr any, handle uintptr, name string) {
	purego.RegisterLibFunc(fptr, handle, name)
}

// NewCallback returns a C-callable function pointer that invokes the Go function
// fn, for C APIs that take a callback — the direction [Call] cannot express, since
// it only calls outward. Pass the result as a uintptr argument to [Call] or as a
// func-typed argument to a [Register]ed function.
//
// fn must take arguments no wider than a uintptr and return zero or one
// uintptr-sized value. On Windows, passing or returning structs through a
// callback is not supported. See [purego.NewCallback].
//
// The callback and its memory live for the life of the process and are never
// released, and purego guarantees only 2000 of them. Registration does not
// deduplicate: every call consumes an entry, even for a func value already
// registered, so a callback created inside a loop eventually panics
// (ebitengine/purego#521). A C API with a userdata or context parameter should
// register one callback per signature and carry the closure's identity through
// that parameter instead.
func NewCallback(fn any) uintptr {
	return purego.NewCallback(fn)
}
