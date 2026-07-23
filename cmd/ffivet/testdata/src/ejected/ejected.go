// Package ejected models a downstream copy of the ffi funnel — the shape ffivet
// lints when retargeted with -pkg ejected -funcs Call1,Call2 -target-pins. The
// Call<N> entry points carry //go:uintptrescapes, so a caller that converts a Go
// pointer directly in a Call<N> argument is already pinned and must not be flagged.
// The directive covers only that shape: a pointer laundered to a uintptr local
// first (or hidden behind arithmetic or a named-uintptr detour) arrives at the
// target as a plain integer, is not pinned, and still needs a caller-side
// keep-alive — those launderings are checked and flagged even under -target-pins.
package ejected

import (
	"runtime"
	"unsafe"
)

// Call1 is a pinning entry point: its //go:uintptrescapes keeps a pointer argument
// alive and unmoved for the call.
//
//go:uintptrescapes
func Call1(a1 uintptr) uintptr { return a1 }

// Call2 is a second pinning entry point.
//
//go:uintptrescapes
func Call2(a1, a2 uintptr) uintptr { return a1 + a2 }

// directPinned: a Go pointer converted directly in a Call2 argument. Call2 carries
// //go:uintptrescapes, so it is pinned with no caller keep-alive. Must not flag.
func directPinned() {
	var buf [2]int32
	Call2(uintptr(unsafe.Pointer(&buf[0])), 2)
}

// stillNeedsKeepAlive: a keep-alive here is redundant but harmless — and must also
// not be flagged (the target pins regardless).
func stillNeedsKeepAlive(p *byte) {
	Call1(uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
}

// integerArg: a plain integer into a pinning entry point. No pointer, nothing to
// pin, nothing to flag.
func integerArg(n uintptr) {
	Call1(n)
}

// launderToLocalBad: the coverage-hole case. The Go pointer is laundered to a
// uintptr LOCAL before the Call1 — the conversion is not a Call1 argument, so
// Call1's //go:uintptrescapes never sees it (the pointer is dead at the call; only
// an integer arrives) and there is no keep-alive. Must flag even under
// -target-pins.
func launderToLocalBad(p *byte) {
	u := uintptr(unsafe.Pointer(p)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	Call1(u)
}

// launderToLocalKept: same off-argument launder, but a post-call KeepAlive on the
// same variable discharges the liveness obligation. Clean.
func launderToLocalKept(p *byte) {
	u := uintptr(unsafe.Pointer(p))
	Call1(u)
	runtime.KeepAlive(p)
}

// launderToLocalWrongVar: KeepAlive names the wrong variable, so the leaked
// launder of q is still uncovered. p is safe; q must be flagged.
func launderToLocalWrongVar(p, q *byte) {
	up := uintptr(unsafe.Pointer(p))
	uq := uintptr(unsafe.Pointer(q)) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	Call2(up, uq)
	runtime.KeepAlive(p) // covers p, not q
}

// inArgListStillClean: the conversion sits directly in Call1's argument list, so
// Call1's //go:uintptrescapes pins it — no keep-alive needed, must NOT flag.
// Regression anchor for the hole-fix staying quiet on the correct pattern.
func inArgListStillClean(p *byte) {
	Call1(uintptr(unsafe.Pointer(p)))
}

// word is a named type with underlying uintptr, for namedDetour.
type word uintptr

// namedDetour: the argument is uintptr(word(unsafe.Pointer(p))) — inside Call1's
// argument extent, but the compiler's rewrite fires only when the argument is
// itself an unsafe.Pointer-to-uintptr conversion; here the outer conversion's
// operand is a word, so nothing is pinned. In-extent is not enough — must flag.
func namedDetour(p *byte) {
	Call1(uintptr(word(unsafe.Pointer(p)))) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
}

// arithmeticDetour: uintptr(unsafe.Pointer(p))+8 as the argument. The argument is
// an addition, not a conversion, so the target's directive does not pin the
// pointer even though the conversion is textually inside the argument list. Must
// flag.
func arithmeticDetour(p *[16]byte) {
	Call1(uintptr(unsafe.Pointer(p)) + 8) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
}
