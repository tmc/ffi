//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"math"
	"testing"
)

// BenchmarkCall benchmarks the primary entry point on a mixed int/float call and
// gates its zero-allocation property.
func BenchmarkCall(b *testing.B) {
	fn := buildSym(b, srcImix4f, "imix4f")
	var args [MaxArgs]uintptr
	args[0], args[1], args[2], args[3] = 1, 2, 3, 4
	args[4] = uintptr(math.Float32bits(0.5))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Call(fn, 5, &args, 1<<4)
	}
}
