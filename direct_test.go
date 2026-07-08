//go:build !386 && !arm && !ppc64le && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"math"
	"testing"

	"github.com/ebitengine/purego"
)

// simulates a generated call site: inline fixed arrays, direct CallN, no named
// per-arity wrapper. This is the pattern a code generator emits.
func BenchmarkDirectGeneratedSite(b *testing.B) {
	h := buildLibB(b)
	fn, _ := purego.Dlsym(h, "imix4f")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		var ints [maxArgs]uintptr
		var floats [8]uintptr
		ints[0], ints[1], ints[2], ints[3] = 1, 2, 3, 4
		floats[0] = uintptr(math.Float32bits(0.5))
		CallN(fn, &ints, &floats, 0)
	}
}

func TestDirectGeneratedSite(t *testing.T) {
	h := buildLibB(t)
	fn, _ := purego.Dlsym(h, "imix4f")
	var ints [maxArgs]uintptr
	var floats [8]uintptr
	ints[0], ints[1], ints[2], ints[3] = 1, 2, 3, 4
	floats[0] = uintptr(math.Float32bits(0.5))
	r1, _, _ := CallN(fn, &ints, &floats, 0)
	if int64(r1) != 9321 {
		t.Fatalf("direct site = %d, want 9321", int64(r1))
	}
}
