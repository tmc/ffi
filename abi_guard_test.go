// abi_guard_test.go is the safety net for the //go:linkname coupling in ffi.go.
// It fails loudly if purego's internal syscallArgs layout, the syscall trampoline
// contract, or the sync.Pool recycle behavior drifts from what this package
// assumes. Run it on every supported architecture in CI.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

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

// TestABILayout pins the shadow struct size AND the offsets of the region
// boundaries. purego.syscallArgs is fn + 32 int slots + 8 float slots + arm64_r8 =
// 42 words. Every field is a uintptr, so a size check alone cannot catch a field
// reorder (e.g. floats moved ahead of ints) that would silently swap the integer
// and float register files. The offset assertions catch that: purego's assembly
// reads f1 at word 33 and arm64_r8 at word 41, so if those move, this fails before
// any wrong-result ships.
func TestABILayout(t *testing.T) {
	const word = unsafe.Sizeof(uintptr(0))
	const wantWords = 1 + 32 + 8 + 1 // fn, a1..a32, f1..f8, arm64_r8
	if got := unsafe.Sizeof(syscallArgs{}); got != wantWords*word {
		t.Fatalf("syscallArgs size = %d bytes, want %d; purego layout changed — update the shadow struct",
			got, wantWords*int(word))
	}
	var s syscallArgs
	for _, c := range []struct {
		name string
		off  uintptr
		want uintptr // in words
	}{
		{"a1", unsafe.Offsetof(s.a1), 1},
		{"f1", unsafe.Offsetof(s.f1), 33},
		{"arm64_r8", unsafe.Offsetof(s.arm64_r8), 41},
	} {
		if got := c.off / word; got != c.want {
			t.Errorf("Offsetof(%s) = word %d, want %d; purego reordered fields — update the shadow struct",
				c.name, got, c.want)
		}
	}
}

// TestTrampolinePopulated confirms purego's init actually populated the linkname'd
// trampoline address. A zero here (e.g. a broken CGO-mode init) would otherwise
// surface as a null jump inside cgocall on the first real call.
func TestTrampolinePopulated(t *testing.T) {
	if syscallXABI0 == 0 {
		t.Fatal("syscallXABI0 == 0: purego trampoline address not populated")
	}
}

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
