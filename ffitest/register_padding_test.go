//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffitest

import (
	"runtime"
	"testing"

	"github.com/tmc/ffi"
)

// TestRegister_StructPadding checks a byte followed by a padded int64 field.
// ebitengine/purego#520 misplaces these fields on amd64: the identity call
// returns {0x22, 0} instead of {0x11, 0x2222222222222222}.
func TestRegister_StructPadding(t *testing.T) {
	if runtime.GOARCH == "amd64" {
		t.Skip("ebitengine/purego#520: mixed-size struct field offsets on amd64")
	}
	type padded struct {
		A int8
		B int64
	}
	const src = `
#include <stdint.h>
typedef struct { int8_t a; int64_t b; } padded;
padded identity(padded p) { return p; }
int64_t field_b(padded p) { return p.b; }
`
	want := padded{0x11, 0x2222222222222222}
	t.Run("identity", func(t *testing.T) {
		var identity func(padded) padded
		ffi.Register(&identity, buildSym(t, src, "identity"))
		if got := identity(want); got != want {
			t.Fatalf("identity(%+v) = %+v, want %+v", want, got, want)
		}
	})
	// A scalar return checks argument placement independently of struct returns.
	t.Run("field", func(t *testing.T) {
		var fieldB func(padded) int64
		ffi.Register(&fieldB, buildSym(t, src, "field_b"))
		if got := fieldB(want); got != want.B {
			t.Fatalf("field_b(%+v) = %#x, want %#x", want, got, want.B)
		}
	})
}
