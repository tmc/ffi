//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"math"
	"testing"

	"github.com/ebitengine/purego"
)

// TestCall_Positional exercises the portable Call entry point with a signature
// that interleaves an integer and a float in adjacent positions — the case a
// positional API must get right and a separate-register-file API can express only
// by luck of ordering.
func TestCall_Positional(t *testing.T) {
	h := buildLibNamed(t, `
#include <stdint.h>
// interleaved: int, float, int, float -> lands result in the integer lane.
int64_t ifif(int64_t a, float b, int64_t c, float d){
    return a + (int64_t)b*10 + c*100 + (int64_t)d*1000;
}
`)
	fn, err := purego.Dlsym(h, "ifif")
	if err != nil {
		t.Fatal(err)
	}
	var args [MaxArgs]uintptr
	args[0] = 1
	args[1] = uintptr(math.Float32bits(2))
	args[2] = 3
	args[3] = uintptr(math.Float32bits(4))
	// positions 1 and 3 are floats.
	const mask = 1<<1 | 1<<3
	// ifif(1,2,3,4) = 1 + 20 + 300 + 4000 = 4321
	r1, _, _ := Call(fn, 4, &args, mask)
	if int64(r1) != 4321 {
		t.Fatalf("Call ifif = %d, want 4321 (positional int/float ABI wrong)", int64(r1))
	}
}

// TestCallFloat_Positional checks the portable float-result path: a float32 return
// from a mixed positional call.
func TestCallFloat_Positional(t *testing.T) {
	h := buildLibNamed(t, `
#include <stdint.h>
float scaleif(int64_t n, float f){ return (float)n * f; }
`)
	fn, err := purego.Dlsym(h, "scaleif")
	if err != nil {
		t.Fatal(err)
	}
	var args [MaxArgs]uintptr
	args[0] = 6
	args[1] = uintptr(math.Float32bits(7))
	// scaleif(6, 7) = 42
	_, rf1 := CallFloat(fn, 2, &args, 1<<1)
	if got := math.Float32frombits(uint32(rf1)); got != 42 {
		t.Fatalf("CallFloat scaleif = %v, want 42", got)
	}
}

// TestCall_ZeroAlloc asserts the portable path is allocation-free.
func TestCall_ZeroAlloc(t *testing.T) {
	h := buildLibNamed(t, `
#include <stdint.h>
int64_t addi(int64_t a, int64_t b){ return a + b; }
`)
	fn, err := purego.Dlsym(h, "addi")
	if err != nil {
		t.Fatal(err)
	}
	var args [MaxArgs]uintptr
	args[0], args[1] = 2, 3
	allocs := testing.AllocsPerRun(1000, func() {
		Call(fn, 2, &args, 0)
	})
	if allocs != 0 {
		t.Fatalf("Call = %v allocs/op, want 0", allocs)
	}
}
