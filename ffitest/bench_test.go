//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffitest

import (
	"math"
	"testing"

	"github.com/tmc/ffi"
)

// BenchmarkCall benchmarks the primary entry point on a mixed int/float call and
// gates its zero-allocation property.
func BenchmarkCall(b *testing.B) {
	fn := buildSym(b, srcImix4f, "imix4f")
	var args [ffi.MaxArgs]uintptr
	args[0], args[1], args[2], args[3] = 1, 2, 3, 4
	args[4] = uintptr(math.Float32bits(0.5))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ffi.Call(fn, 5, &args, 1<<4)
	}
}
