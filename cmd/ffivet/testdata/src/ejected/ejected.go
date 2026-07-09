// Package ejected models a downstream copy of the ffi funnel — the shape ffivet
// lints when retargeted with -pkg ejected -funcs Call1,Call2 -target-pins. The
// Call<N> entry points carry //go:uintptrescapes, so a caller that converts a Go
// pointer directly in a Call<N> argument is already pinned and must not be flagged;
// a call to a non-pinning entry point (noescapeFwd) still requires a keep-alive.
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
