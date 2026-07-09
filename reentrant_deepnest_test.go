// reentrant_deepnest_test.go is the regression guard for the dispatch reentrancy fix.
// It drives a recursive Go->C->Go callback graph to depth 6: each level saves a
// distinct sentinel through a C roundtrip whose callback churns nested ffi calls and
// then recurses one level deeper, and asserts the sentinel reads back unchanged.
//
// This test distinguishes a correct dispatch from a broken one:
//
//   - A shared pooled syscallArgs would recycle an outer frame's in-flight struct in a
//     nested call and corrupt the outer results.
//   - A frame-local struct kept on the stack via //go:noescape corrupts differently:
//     the deeply nested callback grows the goroutine stack, relocating the struct, so
//     purego's trampoline writes results to the stale address (deterministic failure at
//     level 3). TestDeepNestPreGrown below is the control that pins the mechanism to
//     stack growth.
//
// The current dispatch escapes the struct to the heap (runtime_cgocall is not
// //go:noescape), giving it a stable address across stack growth. All three tests here
// must pass; they fail on the //go:noescape frame-local variant.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"runtime"
	"testing"
	"unsafe"
)

// TestDeepNestReentrancyRepro recursively nests roundtrip to depth 6. At each level,
// roundtrip saves *p across a callback that (a) makes several flat nested store calls
// to churn dispatch, then (b) recurses one level deeper. Every level asserts its own
// sentinel survived. A dispatch that lets its result struct be aliased or relocated
// mid-call corrupts at least one level.
func TestDeepNestReentrancyRepro(t *testing.T) {
	roundtrip := buildSym(t, srcReentrant, "roundtrip")
	store := buildSym(t, srcReentrant, "store")

	const depth = 6
	var scratch int64

	// churn does several flat nested ffi calls to recycle dispatch buffers.
	churn := func(level int) {
		for i := int64(0); i < 8; i++ {
			var a [MaxArgs]uintptr
			a[0] = uintptr(unsafe.Pointer(&scratch))
			a[1] = uintptr(int64(level)*1000 + i + 1)
			Call(store, 2, &a, 0)
			if want := int64(level)*1000 + i + 1; scratch != want {
				t.Errorf("level %d nested store %d: scratch=%d want %d", level, i, scratch, want)
			}
		}
		runtime.KeepAlive(&scratch)
	}

	var nest func(level int)
	nest = func(level int) {
		// Distinct per-level sentinel; roundtrip must return it unchanged after the
		// callback (churn + deeper recursion) runs.
		sentinel := int64(0x1000000000000000) | int64(level)
		cell := sentinel

		callback := func() {
			churn(level)
			if level > 0 {
				nest(level - 1)
			}
		}
		cb := NewCallback(callback)

		var args [MaxArgs]uintptr
		args[0] = cb
		args[1] = uintptr(unsafe.Pointer(&cell))
		r1, _, _ := Call(roundtrip, 2, &args, 0)
		runtime.KeepAlive(&cell)

		if int64(r1) != sentinel {
			t.Fatalf("level %d: outer pointer read back as %#x, want %#x: a nested "+
				"reentrant dispatch corrupted this frame's in-flight args",
				level, uint64(r1), uint64(sentinel))
		}
	}

	nest(depth)
}

//go:noinline
func growStack(n int) int64 {
	if n == 0 {
		return 0
	}
	var pad [512]byte
	pad[0] = byte(n)
	return int64(pad[0]) + growStack(n-1)
}

// TestDeepNestPreGrown is the control that pins the failure mechanism to goroutine
// stack growth. It pre-grows the stack, then runs the same depth-6 nest. On the broken
// //go:noescape variant this passes (no growth mid-call, so the frame-local struct is
// not relocated) while TestDeepNestReentrancyRepro fails — isolating stack-move as the
// cause. On the current heap-escaping dispatch both pass.
func TestDeepNestPreGrown(t *testing.T) {
	_ = growStack(4000) // grow well past what the nest needs
	roundtrip := buildSym(t, srcReentrant, "roundtrip")

	const depth = 6
	var pin runtime.Pinner
	defer pin.Unpin()

	var nest func(level int)
	nest = func(level int) {
		sentinel := int64(0x1000000000000000) | int64(level)
		cell := new(int64)
		*cell = sentinel
		pin.Pin(cell)
		callback := func() {
			if level > 0 {
				nest(level - 1)
			}
		}
		cb := NewCallback(callback)
		var args [MaxArgs]uintptr
		args[0] = cb
		args[1] = uintptr(unsafe.Pointer(cell))
		r1, _, _ := Call(roundtrip, 2, &args, 0)
		runtime.KeepAlive(cell)
		if int64(r1) != sentinel {
			t.Fatalf("level %d: read back %#x want %#x", level, uint64(r1), uint64(sentinel))
		}
	}
	nest(depth)
}
