// buildsym_test.go holds the shared fixture builders for the cc-based conformance
// tests. They live apart from the tests that use them because an ejected copy may
// have to supply its own: this implementation resolves symbols through purego, which
// an inline-mode eject has no module dependency on. cmd/ffi-eject substitutes a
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

// buildDylib compiles code into a shared library and returns its path.
func buildDylib(tb testing.TB, code string) string {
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
	args := []string{"-shared", "-fPIC", "-o", lib, src}
	if runtime.GOOS == "darwin" {
		// Under Rosetta the test binary is amd64 while cc defaults to the host's
		// arm64, and dlopen then rejects the library as an incompatible
		// architecture. Name the architecture the binary was built for.
		arch := runtime.GOARCH
		if arch == "amd64" {
			arch = "x86_64"
		}
		args = append([]string{"-arch", arch}, args...)
	}
	if out, err := exec.Command(cc, args...).CombinedOutput(); err != nil {
		tb.Fatalf("cc: %v\n%s", err, out)
	}
	return lib
}

// buildLib compiles code into a shared library, loads it, and returns the handle. It
// is the handle-returning sibling of buildSym, for tests that resolve symbols by name
// themselves.
//
// Like buildSym it loads through purego rather than ffi.Open, so the tests depending
// on it do not require the loader tier. RegisterLib needs a handle, but it does not
// need ffi's loader to have produced one; tying the register tier's tests to the
// loader tier is what made a -with-register eject fail to build on its own.
func buildLib(tb testing.TB, code string) uintptr {
	tb.Helper()
	h, err := purego.Dlopen(buildDylib(tb, code), purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { purego.Dlclose(h) })
	return h
}

// buildSym compiles code into a shared library, loads it, and returns the address of
// sym. It is the single fixture builder for the cc-based tests.
//
// It resolves through purego rather than ffi.Open/ffi.Sym so that the tests depending
// on it do not require the loader tier, which cmd/ffi-eject omits unless -with-loader
// is passed. The loader itself is covered separately.
func buildSym(tb testing.TB, code, sym string) uintptr {
	tb.Helper()
	fn, err := purego.Dlsym(buildLib(tb, code), sym)
	if err != nil {
		tb.Fatal(err)
	}
	return fn
}
