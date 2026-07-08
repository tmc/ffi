//go:build !386 && !arm && !ppc64le && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"testing"

	"github.com/ebitengine/purego"
)

func BenchmarkCall4Float32(b *testing.B) {
	h := buildLibB(b)
	fn, err := purego.Dlsym(h, "imix4f")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Call4Float32(fn, 1, 2, 3, 4, 0.5)
	}
}

// imix4f returns an int64 (lands in a1) computed from 4 ints + 1 trailing float,
// so we can verify the mixed int/float ABI through the integer result.
func buildLibB(tb testing.TB) uintptr {
	tb.Helper()
	return buildLibNamed(tb, `
#include <stdint.h>
int64_t imix4f(int64_t a1,int64_t a2,int64_t a3,int64_t a4,float f1){
    return a1 + a2*10 + a3*100 + a4*1000 + (int64_t)(f1*10000.0f);
}
`)
}

func TestCall4Float32_Correct(t *testing.T) {
	h := buildLibB(t)
	fn, err := purego.Dlsym(h, "imix4f")
	if err != nil {
		t.Fatal(err)
	}
	// imix4f(1,2,3,4, 0.5) = 1 + 20 + 300 + 4000 + (int)(0.5*10000) = 4321 + 5000 = 9321
	r1, _, _ := Call4Float32(fn, 1, 2, 3, 4, 0.5)
	if int64(r1) != 9321 {
		t.Fatalf("Call4Float32 = %d, want 9321 (mixed int/float ABI wrong)", int64(r1))
	}
}
