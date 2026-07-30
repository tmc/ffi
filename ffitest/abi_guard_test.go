// abi_guard_test.go holds the //go:linkname safety-net tests that need a C
// compiler (via cc) to build shared libraries, plus the shared build helper the
// other cc-based tests use. The compiler-free layout guards live in
// abi_layout_test.go so they can also run on windows/arm64, where no cc is assumed.
// Together they fail loudly if purego's syscallArgs layout, the trampoline
// contract, or the sync.Pool recycle behavior drifts.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffitest

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ebitengine/purego"
	"github.com/tmc/ffi"
)

// buildSym compiles the C source in code, loads it, and resolves sym, returning
// the function pointer. It is the single fixture builder for the cc-based tests.
//
// It resolves through purego rather than ffi.Open/ffi.Sym so that the tests
// depending on it do not require the loader tier, which cmd/ffi-eject omits
// unless -with-loader is passed. The loader itself is covered separately.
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
	if out, err := exec.Command(cc, "-shared", "-fPIC", "-o", lib, src).CombinedOutput(); err != nil {
		tb.Fatalf("cc: %v\n%s", err, out)
	}
	h, err := purego.Dlopen(lib, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		tb.Fatal(err)
	}
	fn, err := purego.Dlsym(h, sym)
	if err != nil {
		tb.Fatal(err)
	}
	return fn
}

// srcSum15 is a 15-integer-argument function whose >6-register args spill to the
// stack; its result lands in the integer return lane.
const srcSum15 = `
#include <stdint.h>
int64_t sum15(int64_t a1,int64_t a2,int64_t a3,int64_t a4,int64_t a5,
              int64_t a6,int64_t a7,int64_t a8,int64_t a9,int64_t a10,
              int64_t a11,int64_t a12,int64_t a13,int64_t a14,int64_t a15){
    return a1+a2+a3+a4+a5+a6+a7+a8+a9+a10+a11+a12+a13+a14+a15;
}`

// TestABIReuse calls twice through the funnel; both results must be correct. This
// catches a recycle-aliasing regression like the one #457 fixed — where a stale or
// aliased *syscallArgs would corrupt a subsequent call.
func TestABIReuse(t *testing.T) {
	fn := buildSym(t, srcSum15, "sum15")
	for i := 0; i < 2; i++ {
		var args [ffi.MaxArgs]uintptr
		for k := 0; k < 15; k++ {
			args[k] = uintptr(k + 1) // 1..15, sum = 120
		}
		r1, _, _ := ffi.Call(fn, 15, &args, 0)
		if int64(r1) != 120 {
			t.Fatalf("iter %d: sum15 = %d, want 120 (pool recycle or layout drift)", i, int64(r1))
		}
	}
}

// TestABIAllocBudget asserts that the dispatch pool eliminates steady-state
// allocation after warmup.
func TestABIAllocBudget(t *testing.T) {
	fn := buildSym(t, srcSum15, "sum15")
	var args [ffi.MaxArgs]uintptr
	args[0] = 1
	allocs := testing.AllocsPerRun(1000, func() {
		ffi.Call(fn, 15, &args, 0)
	})
	if allocs != 0 {
		t.Fatalf("ffi.Call = %v allocs/op, want 0", allocs)
	}
}
