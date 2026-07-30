// Tests for the reflection-based Register/RegisterLib/NewCallback wrappers — the
// signatures the positional Call funnel cannot express: a typed float return,
// struct-by-value arguments and returns, and a C-to-Go callback. They need a C
// compiler (via buildSym), so they share the cc-based build tag; struct passing is
// amd64/arm64 only, which every target here satisfies.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffitest

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/tmc/ffi"
)

// TestRegister_FloatReturn calls a float32-returning function through a real Go
// signature instead of CallFloat's array-and-mask, proving Register decodes the
// float result register.
func TestRegister_FloatReturn(t *testing.T) {
	fn := buildSym(t, `#include <stdint.h>
float scaleif(int64_t n, float f){ return (float)n * f; }`, "scaleif")
	var scaleif func(n int64, f float32) float32
	ffi.Register(&scaleif, fn)
	if got := scaleif(6, 7); got != 42 {
		t.Fatalf("scaleif(6,7) = %v, want 42", got)
	}
}

// TestRegister_StructByValue passes a small struct by value and receives one back —
// the case the uintptr funnel cannot represent. The Go struct mirrors the C
// layout field-for-field.
func TestRegister_StructByValue(t *testing.T) {
	fn := buildSym(t, `#include <stdint.h>
typedef struct { int64_t x, y; } point;
point shift(point p, int64_t dx, int64_t dy){ point r = { p.x+dx, p.y+dy }; return r; }`, "shift")
	type point struct{ X, Y int64 }
	var shift func(p point, dx, dy int64) point
	ffi.Register(&shift, fn)
	got := shift(point{3, 4}, 10, 20)
	if got != (point{13, 24}) {
		t.Fatalf("shift = %+v, want {13 24}", got)
	}
}

// TestNewCallback passes a Go function to C as a callback and confirms C invokes
// it — the inward direction Call cannot express. apply calls back with each
// element; the Go callback sums them.
func TestNewCallback(t *testing.T) {
	fn := buildSym(t, `#include <stdint.h>
typedef void (*cb)(int64_t);
void apply(cb f, int64_t a, int64_t b, int64_t c){ f(a); f(b); f(c); }`, "apply")
	var apply func(cb uintptr, a, b, c int64)
	ffi.Register(&apply, fn)
	var sum int64
	cb := ffi.NewCallback(func(v int64) { sum += v })
	apply(cb, 3, 4, 5)
	if sum != 12 {
		t.Fatalf("callback sum = %d, want 12", sum)
	}
}

// TestRegisterLib binds a function by name through a library handle, the typed
// counterpart to Sym+Call. It builds and opens the library itself so the by-name
// lookup path in RegisterLib is what is exercised.
func TestRegisterLib(t *testing.T) {
	h := buildLib(t, `#include <stdint.h>
int64_t addi(int64_t a, int64_t b){ return a + b; }`)
	var addi func(a, b int64) int64
	ffi.RegisterLib(&addi, h, "addi")
	if got := addi(2, 3); got != 5 {
		t.Fatalf("addi(2,3) = %d, want 5", got)
	}
}

// buildLib compiles code into a shared library, opens it, and returns the handle
// (closed at test end). It is the handle-returning sibling of buildSym, for tests
// that resolve symbols by name themselves.
func buildLib(tb testing.TB, code string) uintptr {
	tb.Helper()
	dir := tb.TempDir()
	src := filepath.Join(dir, "g.c")
	if err := os.WriteFile(src, []byte(code), 0o644); err != nil {
		tb.Fatal(err)
	}
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	lib := filepath.Join(dir, "libg"+ext)
	cc := os.Getenv("CC")
	if cc == "" {
		cc = "cc"
	}
	if out, err := exec.Command(cc, "-shared", "-fPIC", "-o", lib, src).CombinedOutput(); err != nil {
		tb.Fatalf("cc: %v\n%s", err, out)
	}
	h, err := ffi.Open(lib)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { ffi.Close(h) })
	return h
}
