// reentrant_test.go exercises the Go->C->Go reentrancy path of the dispatch funnel:
// an outer ffi call whose C function invokes a Go callback that itself makes nested
// ffi calls. dispatch keeps its syscallArgs frame-local (not pooled) so a nested call
// cannot corrupt the outer call's in-flight image.
//
// This is a SMOKE test, not a reproducing regression guard. A two-level nest cannot
// exhibit the shared-pool corruption the frame-local design prevents: with a
// sync.Pool the outer call's struct is checked out (not returned) for the whole call,
// so a nested Get returns a DISTINCT struct and never aliases it. The actual
// production corruption needs deep pool churn (>=3 levels where a Put recycles a
// struct a live sibling frame still reads) that a self-contained unit test cannot
// cheaply force -- verified: this test passes on both the frame-local and the old
// pooled dispatch. The reproducing guard lives at the consumer level, where a real
// deep callback graph exercises the churn (e.g. mlx-go-lm's TestForwardNoCallbackPanic
// for internal/mlxpurego, which shares this bug's shape). This test still has value:
// it proves basic Go->C->Go reentrancy works end to end through Call + NewCallback.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffitest

import (
	"runtime"
	"testing"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/tmc/ffi"
)

// srcReentrant defines:
//
//   - roundtrip(cb, p): saves *p, invokes the Go callback cb (which makes its own
//     nested ffi calls), then returns *p. A correct call returns the value the caller
//     stored at p, unchanged by anything the callback did. If a nested dispatch from
//     inside the callback clobbered this frame's in-flight args, the pointer p read
//     back after the callback is wrong and roundtrip returns garbage.
//   - store(p, v): writes v through pointer p; the callback drives it repeatedly to
//     churn dispatch, matching the pointer-write-from-callback shape that surfaced the
//     mlxpurego reentrancy bug.
const srcReentrant = `
#include <stdint.h>
typedef void (*cb_t)(void);
int64_t roundtrip(cb_t cb, int64_t *p){ int64_t saved = *p; cb(); (void)saved; return *p; }
void store(int64_t *p, int64_t v){ *p = v; }
`

// TestDispatchReentrantSmoke runs a Go->C->Go call whose callback makes nested ffi
// calls and checks the outer call's pointer argument survives them. See the file
// comment: this is a smoke test that exercises the reentrancy path; it does not
// reproduce the shared-pool corruption (which needs deeper churn than a unit test can
// cheaply force), so it passes on both the frame-local and old pooled dispatch.
func TestDispatchReentrantSmoke(t *testing.T) {
	roundtrip := buildSym(t, srcReentrant, "roundtrip")
	store := buildSym(t, srcReentrant, "store")

	// outer is the caller-owned cell roundtrip returns. The callback writes to its own
	// separate cells so the outer value must be untouched by the nested calls.
	outer := int64(0x5152535455565758)
	var scratch int64

	// Both cells are written by C through a laundered uintptr, so they must be
	// pinned, not merely kept alive: KeepAlive stops reclamation but not movement,
	// and the callback below grows the stack (see noescape_probe_test.go). Each is
	// pinned in the scope that launders it, so the guard is visible at the call.
	var pin runtime.Pinner
	pin.Pin(&outer)
	defer pin.Unpin()

	callback := func() {
		var sp runtime.Pinner
		sp.Pin(&scratch)
		defer sp.Unpin()

		// Several nested Go->C dispatches, each writing a pointer arg. This is the
		// churn that would recycle a shared dispatch buffer while the outer roundtrip
		// call's frame is still live on the C stack above us.
		for i := int64(0); i < 8; i++ {
			var a [ffi.MaxArgs]uintptr
			a[0] = uintptr(unsafe.Pointer(&scratch))
			a[1] = uintptr(i + 1)
			ffi.Call(store, 2, &a, 0)
			if scratch != i+1 {
				t.Errorf("nested store %d wrote %d", i, scratch)
			}
		}
	}
	cb := purego.NewCallback(callback)

	var args [ffi.MaxArgs]uintptr
	args[0] = cb
	args[1] = uintptr(unsafe.Pointer(&outer))
	r1, _, _ := ffi.Call(roundtrip, 2, &args, 0)

	if int64(r1) != 0x5152535455565758 {
		t.Fatalf("outer pointer read back as %#x, want %#x: a nested reentrant dispatch "+
			"corrupted the outer call's in-flight args (shared-buffer aliasing)",
			uint64(r1), uint64(0x5152535455565758))
	}
}
