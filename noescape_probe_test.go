// SPDX-License-Identifier: Apache-2.0

// noescape_probe_test.go is the pre-build soundness probe for the ffi-eject
// generator's noescape/U-variant emission (design step 0). It establishes, on
// ffi's real Call path, the exact boundary a GENERATED wrapper must enforce:
//
//   - U-VARIANT (sound): the caller converts &buf to uintptr in its OWN frame and
//     calls runtime.KeepAlive(&buf) AFTER Call returns. buf stays pinned across
//     the synchronous C write. This must be corruption-free under aggressive GC.
//
//   - NAIVE (unsound): the pointer is laundered to uintptr with NO trailing
//     KeepAlive, so buf's only live reference is an integer the GC cannot see.
//     Under aggressive GC the object can be reclaimed/finalized mid-call. The
//     probe proves the naive path is observably unsafe, so the generator is never
//     allowed to emit it.
//
// The generator rule this pins: when a wrapper passes a Go-pointer buffer through
// the funnel, it MUST bracket the call with a caller-frame KeepAlive (or Pinner),
// never rely on the uintptr argument to keep the object alive.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"runtime"
	"testing"
	"unsafe"
)

// srcWriteBuf writes a sentinel through a caller-provided buffer pointer, the
// canonical "C writes into a Go-owned buffer" shape.
const srcWriteBuf = `
#include <stdint.h>
void writebuf(int64_t *buf, int64_t val){ buf[0] = val; }`

// gcSpin runs a background goroutine that forces GC repeatedly until stopped, so
// any window in which a buffer is unreachable is likely to be collected.
func gcSpin() (stop func()) {
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			default:
				runtime.GC()
				_ = make([]byte, 1<<16)
			}
		}
	}()
	return func() { close(done) }
}

// callWriteBufKept is the U-VARIANT caller: launder in-frame, KeepAlive after.
// This is the shape the generator must emit.
func callWriteBufKept(fn uintptr, buf *int64, val int64) {
	var args [MaxArgs]uintptr
	args[0] = uintptr(unsafe.Pointer(buf))
	args[1] = uintptr(val)
	Call(fn, 2, &args, 0)
	runtime.KeepAlive(buf) // the load-bearing line
}

// TestNoescapeProbe_UVariantStable asserts the sound path never corrupts: across
// many iterations under aggressive GC, the C write always lands and reads back.
func TestNoescapeProbe_UVariantStable(t *testing.T) {
	fn := buildSym(t, srcWriteBuf, "writebuf")
	stop := gcSpin()
	defer stop()
	for i := 0; i < 100000; i++ {
		buf := new(int64)
		callWriteBufKept(fn, buf, int64(i))
		if got := *buf; got != int64(i) {
			t.Fatalf("iter %d: U-variant path corrupted: got %d want %d", i, got, i)
		}
	}
}

// TestNoescapeProbe_NaiveUnsafe demonstrates the failure the generator must avoid.
// A finalizer on the buffer flips a flag; if it fires while the "call" is in
// flight (i.e. the object was unreachable because only a uintptr referenced it),
// the naive path is proven unsafe. We don't pass through C here — we model the
// liveness window directly and deterministically, because relying on a real C
// call to crash is flaky. The point is to show the uintptr alone does NOT keep
// the object alive; the U-variant's KeepAlive does.
func TestNoescapeProbe_NaiveUnsafe(t *testing.T) {
	stop := gcSpin()
	defer stop()

	// window models the in-flight C call: force a GC and let finalizers run.
	window := func() {
		runtime.GC()
		runtime.GC() // second cycle: first frees, finalizers queue; second lets them run
	}

	// NAIVE: object referenced only by a uintptr across the window. Its finalizer
	// SHOULD fire, proving the uintptr does not keep it alive (== UNSAFE if a C
	// call were in flight, since the object could be freed/moved mid-write).
	naiveReclaimed := 0
	for i := 0; i < 2000; i++ {
		buf := new(int64)
		finalized := make(chan struct{})
		runtime.SetFinalizer(buf, func(*int64) { close(finalized) })
		laundered := uintptr(unsafe.Pointer(buf))
		buf = nil // drop typed ref — only the (GC-invisible) uintptr remains
		window()
		select {
		case <-finalized:
			naiveReclaimed++ // reclaimed while "in flight" — the hazard
		default:
		}
		runtime.KeepAlive(laundered) // uintptr KeepAlive is a no-op for liveness
	}

	// CONTROL (U-VARIANT): identical, but the typed pointer is KeepAlive'd across
	// the window. Its finalizer must NEVER fire during the window.
	controlReclaimed := 0
	for i := 0; i < 2000; i++ {
		buf := new(int64)
		finalized := make(chan struct{})
		runtime.SetFinalizer(buf, func(*int64) { close(finalized) })
		_ = uintptr(unsafe.Pointer(buf))
		window()
		select {
		case <-finalized:
			controlReclaimed++ // must stay 0
		default:
		}
		runtime.KeepAlive(buf) // typed KeepAlive: the sound U-variant guard
	}

	if naiveReclaimed == 0 {
		t.Fatalf("probe inconclusive: 0/2000 laundered-only buffers were reclaimed mid-window; "+
			"expected the finalizer to fire without a typed ref (GC tuning issue in the probe)")
	}
	if controlReclaimed != 0 {
		t.Fatalf("control FAILED: %d/2000 KeepAlive'd buffers reclaimed mid-window; "+
			"KeepAlive(&obj) must keep the object alive across the call", controlReclaimed)
	}
	t.Logf("NAIVE path: %d/2000 laundered-only buffers reclaimed mid-window (UNSAFE — generator must never emit this); "+
		"U-VARIANT control: 0/2000 reclaimed (SOUND — the KeepAlive is load-bearing)", naiveReclaimed)
}
