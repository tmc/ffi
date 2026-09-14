// Tests for the generated call-pattern wrappers: correctness of a representative
// wrapper from each family (integer-only, trailing float32/float64, interleaved)
// against real C functions, plus the zero-allocation gate that is the whole point
// of generating these over ffi.Call/CallFloat. Needs a C compiler (cc) to build
// the fixtures, so it shares the parent package's cc-based build tag.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package calls

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/tmc/ffi"
)

// buildSym compiles the C source in code, loads it, and resolves sym.
func buildSym(tb testing.TB, code, sym string) uintptr {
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
	ccArgs := []string{"-shared", "-fPIC", "-o", lib, src}
	if runtime.GOOS == "darwin" {
		// Under Rosetta the test binary is amd64 while cc defaults to the host's
		// arm64, and dlopen then rejects the library as an incompatible
		// architecture. Name the architecture the binary was built for.
		arch := runtime.GOARCH
		if arch == "amd64" {
			arch = "x86_64"
		}
		ccArgs = append([]string{"-arch", arch}, ccArgs...)
	}
	if out, err := exec.Command(cc, ccArgs...).CombinedOutput(); err != nil {
		tb.Fatalf("cc: %v\n%s", err, out)
	}
	h, err := ffi.Open(lib)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { ffi.Close(h) })
	fn, err := ffi.Sym(h, sym)
	if err != nil {
		tb.Fatal(err)
	}
	return fn
}

// TestCall2 checks the integer-only family.
func TestCall2(t *testing.T) {
	fn := buildSym(t, `#include <stdint.h>
int64_t addi(int64_t a, int64_t b){ return a + b; }`, "addi")
	if got := int64(Call2(fn, 2, 3)); got != 5 {
		t.Fatalf("Call2 addi(2,3) = %d, want 5", got)
	}
}

// TestCall2Float32x1 checks the headline mixed int/float32 case: two integer words
// then one trailing C float, returning a float.
func TestCall2Float32x1(t *testing.T) {
	fn := buildSym(t, `#include <stdint.h>
float mix(int64_t a, int64_t b, float f){ return (float)(a + b) + f; }`, "mix")
	if got := Call2Float32x1(fn, 10, 20, 2.5); got != 32.5 {
		t.Fatalf("Call2Float32x1 mix(10,20,2.5) = %v, want 32.5", got)
	}
}

// TestCall1Float64x1 checks a trailing C double.
func TestCall1Float64x1(t *testing.T) {
	fn := buildSym(t, `#include <stdint.h>
double scale(int64_t n, double f){ return (double)n * f; }`, "scale")
	if got := Call1Float64x1(fn, 21, 2.0); got != 42 {
		t.Fatalf("Call1Float64x1 scale(21,2.0) = %v, want 42", got)
	}
}

// TestCall2InterleavedFloat32x1 checks a float positioned between integer words —
// the layout a separate-register-file API gets right only by argument order. The C
// function returns float, matching the wrapper's float32 result.
func TestCall2InterleavedFloat32x1(t *testing.T) {
	fn := buildSym(t, `#include <stdint.h>
float ifi(int64_t a, float b, int64_t c){ return (float)a + b + (float)c; }`, "ifi")
	// ifi(1, 2.5, 3) = 6.5, exact in float32.
	if got := Call2InterleavedFloat32x1(fn, 1, 2.5, 3); got != 6.5 {
		t.Fatalf("Call2InterleavedFloat32x1 ifi(1,2.5,3) = %v, want 6.5", got)
	}
}

// TestFloat32x2 checks two trailing float32 arguments and a float32 return.
func TestFloat32x2(t *testing.T) {
	fn := buildSym(t, `float hyp2(float a, float b){ return a*a + b*b; }`, "hyp2")
	if got := Call0Float32x2(fn, 3, 4); got != 25 {
		t.Fatalf("Call0Float32x2 hyp2(3,4) = %v, want 25", got)
	}
}

// TestAllocBudget gates the generated wrappers' allocation budget: at most one word
// per call, on both the integer and the float paths. The one allowed allocation is the
// dispatch shadow struct, which must escape to the heap for reentrancy safety (see
// ../dispatch_purego.go). Anything above one is a regression.
func TestAllocBudget(t *testing.T) {
	addi := buildSym(t, `#include <stdint.h>
int64_t addi(int64_t a, int64_t b){ return a + b; }`, "addi")
	if a := testing.AllocsPerRun(1000, func() { Call2(addi, 2, 3) }); a > 1 {
		t.Fatalf("Call2 = %v allocs/op, want <= 1", a)
	}
	mix := buildSym(t, `#include <stdint.h>
float mix(int64_t a, int64_t b, float f){ return (float)(a + b) + f; }`, "mix")
	if a := testing.AllocsPerRun(1000, func() { Call2Float32x1(mix, 10, 20, 2.5) }); a > 1 {
		t.Fatalf("Call2Float32x1 = %v allocs/op, want <= 1", a)
	}
}
