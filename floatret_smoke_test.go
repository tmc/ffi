//go:build !386 && !arm && !ppc64le && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"math"
	"runtime"
	"testing"

	"github.com/ebitengine/purego"
)

// TestFloatResultSmoke verifies the funnel's floating-point RESULT path is intact:
// a C function returning a double leaves its value in the first FP result
// register, recoverable from s.f1. The public CallN reads only integer results
// today, but this catches an accidental FP-result clobber if CallN is later
// extended to return float bits.
func TestFloatResultSmoke(t *testing.T) {
	h := buildLibNamed(t, `
#include <stdint.h>
double retmix(int64_t a1, int64_t a2, double f1) { return (double)(a1 + a2) + f1; }
`)
	fn, err := purego.Dlsym(h, "retmix")
	if err != nil {
		t.Fatal(err)
	}
	var ints [MaxArgs]uintptr
	ints[0], ints[1] = 10, 20
	var floats [8]uintptr
	floats[0] = uintptr(math.Float64bits(2.5))
	_, _, _, rf1 := callNFloatResult(fn, &ints, &floats, 0)
	got := math.Float64frombits(uint64(rf1)) // little-endian result lane
	// retmix(10,20,2.5) = 32.5
	if got != 32.5 {
		// On big-endian s390x a float32 return would need the high half, but this
		// is a double (full 64 bits), so the full-word read is correct everywhere.
		t.Fatalf("float result = %v, want 32.5 (GOARCH=%s)", got, runtime.GOARCH)
	}
}
