// abi_layout_test.go holds the compiler-free guards for the //go:linkname
// coupling: the shadow-struct layout and the trampoline-address population. They
// need no C compiler, so they run on every trampoline platform including
// windows/arm64 — the target where the coupling newly extends and where a cc-based
// fixture is not assumed. The build tag must match call_funnel.go.

//go:build ((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || (windows && arm64)

package ffi

import (
	"testing"
	"unsafe"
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
