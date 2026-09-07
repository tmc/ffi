//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffitest

import (
	"runtime"
	"testing"

	"github.com/tmc/ffi"
)

// TestRegister_MixedStruct checks a non-HFA struct containing an int64 and a
// double. ebitengine/purego#522 places its double in a floating-point register
// on non-Darwin arm64, where the whole argument belongs in integer registers.
// On Linux arm64 the identity call returns {1, 0} instead of {1, 2.5}.
func TestRegister_MixedStruct(t *testing.T) {
	if runtime.GOARCH == "arm64" && runtime.GOOS != "darwin" {
		t.Skip("ebitengine/purego#522: non-HFA mixed struct placement on arm64")
	}
	type mixed struct {
		I int64
		D float64
	}
	const src = `
#include <stdint.h>
typedef struct { int64_t i; double d; } mixed;
mixed identity(mixed p) { return p; }
double field_d(mixed p) { return p.d; }
`
	want := mixed{1, 2.5}
	t.Run("identity", func(t *testing.T) {
		var identity func(mixed) mixed
		ffi.Register(&identity, buildSym(t, src, "identity"))
		if got := identity(want); got != want {
			t.Fatalf("identity(%+v) = %+v, want %+v", want, got, want)
		}
	})
	// A scalar return checks argument placement independently of struct returns.
	t.Run("field", func(t *testing.T) {
		var fieldD func(mixed) float64
		ffi.Register(&fieldD, buildSym(t, src, "field_d"))
		if got := fieldD(want); got != want.D {
			t.Fatalf("field_d(%+v) = %v, want %v", want, got, want.D)
		}
	})
}
