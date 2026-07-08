//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"math"
	"testing"

	"github.com/ebitengine/purego"
)

// TestCallNFloat_Double checks that a C function returning a double delivers its
// value in the first FP result register, decodable from the CallNFloat rf1 return.
func TestCallNFloat_Double(t *testing.T) {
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
	_, _, rf1 := CallNFloat(fn, &ints, &floats, 0)
	// retmix(10,20,2.5) = 32.5
	if got := math.Float64frombits(uint64(rf1)); got != 32.5 {
		t.Fatalf("double result = %v, want 32.5", got)
	}
}

// TestCallNFloat_Float32 checks the float32 return path — the case the README's
// powf example needs. A float32 result occupies the low 32 bits of rf1.
func TestCallNFloat_Float32(t *testing.T) {
	h := buildLibNamed(t, `
float scalef(float a, float b) { return a * b; }
`)
	fn, err := purego.Dlsym(h, "scalef")
	if err != nil {
		t.Fatal(err)
	}
	var ints [MaxArgs]uintptr
	var floats [8]uintptr
	floats[0] = uintptr(math.Float32bits(3))
	floats[1] = uintptr(math.Float32bits(14))
	_, _, rf1 := CallNFloat(fn, &ints, &floats, 0)
	// scalef(3, 14) = 42
	if got := math.Float32frombits(uint32(rf1)); got != 42 {
		t.Fatalf("float32 result = %v, want 42", got)
	}
}
