// abi_guard_test.go is the safety net for the //go:linkname coupling in ffi.go.
// It fails loudly if purego's internal syscallArgs layout, the syscall trampoline
// contract, or the sync.Pool recycle behavior drifts from what this package
// assumes. Run it on every supported architecture in CI.

//go:build !386 && !arm && !ppc64le && (darwin || freebsd || linux || netbsd)

package ffi

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"

	"github.com/ebitengine/purego"
)

// TestABILayout pins the shadow struct size. purego.syscallArgs is
// fn + 32 int slots + 8 float slots + arm64_r8 = 42 words. If upstream changes
// the field count, this fails before any wrong-result silently ships.
func TestABILayout(t *testing.T) {
	const wantWords = 1 + 32 + 8 + 1 // fn, a1..a32, f1..f8, arm64_r8
	if got := unsafe.Sizeof(syscallArgs{}); got != wantWords*unsafe.Sizeof(uintptr(0)) {
		t.Fatalf("syscallArgs size = %d bytes, want %d; purego layout changed — update the shadow struct",
			got, wantWords*int(unsafe.Sizeof(uintptr(0))))
	}
}

// buildLib compiles a tiny C library exercising the shapes the bridge relies on.
func buildLib(t *testing.T) uintptr {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "guard.c")
	const code = `
#include <stdint.h>
// mixed int + trailing float: the case SyscallN cannot express.
double mix4f(int64_t a1, int64_t a2, int64_t a3, int64_t a4, double f1) {
    return (double)(a1 + a2*10 + a3*100 + a4*1000) + f1;
}
// 15 ints: exercises the maxArgs path (>8 register args spill to stack).
int64_t sum15(int64_t a1,int64_t a2,int64_t a3,int64_t a4,int64_t a5,
              int64_t a6,int64_t a7,int64_t a8,int64_t a9,int64_t a10,
              int64_t a11,int64_t a12,int64_t a13,int64_t a14,int64_t a15){
    return a1+a2+a3+a4+a5+a6+a7+a8+a9+a10+a11+a12+a13+a14+a15;
}
`
	if err := os.WriteFile(src, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	lib := filepath.Join(dir, "libguard"+ext)
	cc := os.Getenv("CC")
	if cc == "" {
		cc = "cc"
	}
	out, err := exec.Command(cc, "-shared", "-fPIC", "-o", lib, src).CombinedOutput()
	if err != nil {
		t.Fatalf("cc: %v\n%s", err, out)
	}
	h, err := purego.Dlopen(lib, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	return h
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
		var ints [maxArgs]uintptr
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
	var ints [maxArgs]uintptr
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
