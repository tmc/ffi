// Package ffi makes ABI-correct calls to C functions — including mixed
// integer/float signatures — with argument placement that matches the platform C
// ABI, without allocating in the steady state (the per-call argument block is
// pooled; a call allocates only when the pool is empty). On most platforms it reuses
// github.com/ebitengine/purego's
// C-call trampoline (unmodified — no fork, no replace directive); on windows/amd64
// it goes through the standard library's syscall.SyscallN.
//
// The entry points are [Call] and [CallFloat]: they take arguments positionally
// with a bitmask marking which positions are floating-point, which is the only
// shape that expresses every supported ABI (Win64 assigns each of the first
// argument slots to an integer or vector register by position, so a
// separate-register-file API cannot describe it). [CallFloat] returns the
// floating-point result, whose register differs by platform.
//
// [CallWidths] and [CallFloatWidths] also take each argument's size. Only
// darwin/arm64 uses it: Apple's arm64 ABI packs stack arguments (those past the
// eighth integer register) at their natural size, so a C function with an int32,
// int16, int8, or bool among its stack arguments needs the widths to receive them
// at the right offsets. [Call] treats every argument as an 8-byte word.
//
// # How it works
//
// On the trampoline platforms ffi reaches purego's C-call trampoline via
// //go:linkname but supplies its own argument buffer and sync.Pool, so it never
// touches purego's internal pool. The pieces it reaches:
//
//   - runtime.cgocall — the runtime entry that switches to the g0 stack and calls
//     a C function pointer with the libcCall convention. purego linknames it too.
//   - purego.syscallXABI0 — the address of purego's assembly trampoline
//     (syscallX), which reads a *syscallArgs by field offset and invokes the C
//     function. purego fixes this address at link time via a DATA directive in its
//     per-arch assembly, so it is the same under CGO_ENABLED=1 and =0; only the
//     runtime/fakecgo thread bootstrap behind runtime.cgocall differs.
//
// Neither symbol carries a compatibility guarantee. This package is pinned to an
// exact purego version and guarded by ffitest/abi_guard_test.go, which fails loudly if the
// syscallArgs layout or trampoline contract drifts. windows/amd64 uses no linkname
// and has no purego coupling: syscall.SyscallN is the sanctioned path there, and
// the Go runtime mirrors the first argument slots into the vector registers.
//
// # Loading symbols
//
// On the trampoline platforms, load and resolve C symbols with purego
// ([purego.Dlopen], [purego.Dlsym]). purego's Dlopen/Dlsym are not available on
// Windows; use syscall.LoadLibrary and syscall.GetProcAddress (or
// golang.org/x/sys/windows) there. Pass the resolved function pointer to [Call].
//
// A resolved function pointer is only as good as the library that backs it.
// Unloading the library — [Close], purego.Dlclose, FreeLibrary — leaves every
// address resolved from it dangling, and [Call] cannot tell: a stale address is
// non-zero, so it is called like any other and the process jumps into memory it
// no longer owns. Unload only when no call through the library can still happen.
//
// # Limits
//
// At most 8 floating-point arguments are supported on the trampoline platforms
// (the register-file width); unlike integer arguments, floats do not spill to the
// stack there. Variadic C functions that take floating-point arguments cannot be
// called on the System V amd64 ABI (darwin/linux/etc.): it requires AL to hold the
// number of vector registers used, and the trampoline hardcodes it to zero.
// windows/amd64 has neither limit — floats past the first four slots are ordinary
// stack words, and the vector-register mirroring satisfies the Win64 varargs rule.
//
// # Supported platforms
//
// darwin, freebsd, linux, and netbsd on amd64 and arm64; windows on amd64 and
// arm64. Excluded: loong64, riscv64, and s390x need float32-specific argument
// encoding (NaN-boxing or big-endian high-half placement) that this package does
// not yet implement; 386, arm, and ppc64le are unsupported by design (floats are
// not callable through these paths on 32-bit).
package ffi
