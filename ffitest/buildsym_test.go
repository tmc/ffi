// buildsym_test.go holds the shared fixture builder for the cc-based conformance
// tests. It lives apart from the tests that use it because an ejected copy may have
// to supply its own: this implementation resolves symbols through purego, which an
// inline-mode eject has no module dependency on. cmd/ffi-eject substitutes a
// loader-based equivalent there (see conformancePurego).

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffitest

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ebitengine/purego"
)

// buildSym compiles code into a shared library, loads it, and returns the address of
// sym. It is the single fixture builder for the cc-based tests.
//
// It resolves through purego rather than ffi.Open/ffi.Sym so that the tests depending
// on it do not require the loader tier, which cmd/ffi-eject omits unless -with-loader
// is passed. The loader itself is covered separately.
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
