// Shared fixtures for the conformance suite. These live in their own file, and in
// the core tier that cmd/ffi-eject always emits, because tests from every tier use
// them: leaving a helper in an optional file makes an ejected copy fail to build
// whenever that tier is omitted.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffitest

// growStack recurses to force the goroutine stack to grow (and therefore to be
// copied), which is what relocates a stack-resident buffer out from under a
// laundered uintptr.
//
//go:noinline
func growStack(n int) int64 {
	if n == 0 {
		return 0
	}
	var pad [512]byte
	pad[0] = byte(n)
	return int64(pad[0]) + growStack(n-1)
}
