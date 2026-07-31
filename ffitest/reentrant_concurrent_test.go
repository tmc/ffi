// reentrant_concurrent_test.go crosses concurrency with reentrancy. The deepnest
// tests drive nesting on one goroutine, which catches a dispatch that aliases or
// relocates an in-flight argument block within a single stack. It cannot catch a
// pool that hands the same block to two goroutines at once, because with one
// goroutine there is never a second claimant.
//
// Both properties are needed and neither implies the other: a correct single-thread
// checkout discipline can still race across goroutines, and a per-goroutine block
// can still be reused mid-call by a nested one.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffitest

import (
	"sync"
	"testing"

	"github.com/ebitengine/purego"
	"github.com/tmc/ffi"
)

// srcConcurrentReentrant defines a C function that calls back into Go, plus an
// identity the callback re-enters ffi to reach. Each worker therefore holds a Call
// open while making another from inside it.
const srcConcurrentReentrant = `
#include <stdint.h>
typedef uintptr_t (*cb_t)(uintptr_t);
uintptr_t call_cb(cb_t cb, uintptr_t x) { return cb(x); }
uintptr_t identity(uintptr_t x) { return x; }
`

// TestConcurrentReentrancy runs 8 workers, each looping Go->C->Go 200 times with a
// distinct value per iteration. A block shared between two in-flight calls shows up
// as a worker reading back another worker's value, so the assertion is on identity
// of the value rather than on a crash: the corruption this guards against is silent.
func TestConcurrentReentrancy(t *testing.T) {
	callCB := buildSym(t, srcConcurrentReentrant, "call_cb")
	identity := buildSym(t, srcConcurrentReentrant, "identity")

	const (
		workers = 8
		calls   = 200
	)
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// One callback per worker: purego's callback slots are a process-wide
			// budget, so creating one per iteration would exhaust it.
			cb := purego.NewCallback(func(x uintptr) uintptr {
				var args [ffi.MaxArgs]uintptr
				args[0] = x
				r1, _, _ := ffi.Call(identity, 1, &args, 0)
				return r1
			})
			for i := range calls {
				want := uintptr(worker*calls + i + 1)
				var args [ffi.MaxArgs]uintptr
				args[0] = cb
				args[1] = want
				r1, _, _ := ffi.Call(callCB, 2, &args, 0)
				if r1 != want {
					t.Errorf("worker %d call %d: got %d, want %d: an in-flight "+
						"argument block was shared across goroutines", worker, i, r1, want)
					return
				}
			}
		}()
	}
	wg.Wait()
}
