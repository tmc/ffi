// abi_guard_test.go holds the //go:linkname safety-net tests that need a C
// compiler (via cc) to build shared libraries. The compiler-free layout guards
// live in abi_layout_test.go so they can also run on windows/arm64, where no cc is
// assumed. Together they fail loudly if purego's syscallArgs layout, the trampoline
// contract, or the sync.Pool recycle behavior drifts.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ebitengine/purego"
)

// buildLib compiles a library with sum15, a 15-int function that exercises the
// maxArgs path (>8 register args spill to the stack) and lands its result in the
// integer return lane.
func buildLib(t *testing.T) uintptr {
	return buildLibNamed(t, `
#include <stdint.h>
int64_t sum15(int64_t a1,int64_t a2,int64_t a3,int64_t a4,int64_t a5,
              int64_t a6,int64_t a7,int64_t a8,int64_t a9,int64_t a10,
              int64_t a11,int64_t a12,int64_t a13,int64_t a14,int64_t a15){
    return a1+a2+a3+a4+a5+a6+a7+a8+a9+a10+a11+a12+a13+a14+a15;
}
`)
}

// TestABIReuse calls twice through the funnel; both results must be correct. This
// catches a recycle-aliasing regression like the one #457 fixed — where a stale
// or aliased *syscallArgs would corrupt a subsequent call.
func TestABIReuse(t *testing.T) {
	h := buildLib(t)
	sum15, err := purego.Dlsym(h, "sum15")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		var ints [MaxArgs]uintptr
		for k := 0; k < 15; k++ {
			ints[k] = uintptr(k + 1) // 1..15, sum = 120
		}
		r1, _, _ := callNTest(sum15, &ints, 0.0)
		if int64(r1) != 120 {
			t.Fatalf("iter %d: sum15 = %d, want 120 (pool recycle or layout drift)", i, int64(r1))
		}
	}
}

// TestABIZeroAlloc asserts the whole float-call path stays allocation-free — the
// entire reason for the linkname bridge over a variadic call.
func TestABIZeroAlloc(t *testing.T) {
	h := buildLib(t)
	sum15, err := purego.Dlsym(h, "sum15")
	if err != nil {
		t.Fatal(err)
	}
	var ints [MaxArgs]uintptr
	ints[0] = 1
	allocs := testing.AllocsPerRun(1000, func() {
		callNTest(sum15, &ints, 1.0)
	})
	if allocs != 0 {
		t.Fatalf("call path = %v allocs/op, want 0", allocs)
	}
}

func buildLibNamed(tb testing.TB, code string) uintptr {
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
	return h
}
