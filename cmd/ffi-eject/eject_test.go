package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEjectLinknameEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test builds a Unix shared library")
	}
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("cc not found")
	}

	repo := repoRoot(t)
	dir := t.TempDir()
	puregoVersion := "v0.11.0-alpha.6"
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/ejecttest\n\ngo 1.23\n\nrequire github.com/ebitengine/purego "+puregoVersion+"\n")

	err := run(options{
		src:           repo,
		mod:           repo,
		out:           filepath.Join(dir, "internal", "ffi"),
		pkg:           "ffi",
		mode:          "linkname",
		puregoVersion: puregoVersion,
		withWrappers:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(dir, "pow_test.go"), `package ejecttest

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"example.com/ejecttest/internal/ffi"
)

func TestEjectedPowf(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "pow.c")
	if err := os.WriteFile(src, []byte("float wrap_powf(float x, float y){ return __builtin_powf(x, y); }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	lib := filepath.Join(dir, "libpow"+ext)
	if out, err := exec.Command("cc", "-shared", "-fPIC", "-o", lib, src).CombinedOutput(); err != nil {
		t.Fatalf("cc: %v\n%s", err, out)
	}
	h, err := ffi.Open(lib)
	if err != nil {
		t.Fatal(err)
	}
	fn, err := ffi.Sym(h, "wrap_powf")
	if err != nil {
		t.Fatal(err)
	}
	if got := ffi.Call0Float32x2(fn, 2, 10); got != 1024 {
		t.Fatalf("powf(2, 10) = %v, want 1024", got)
	}
}
`)

	cmd := exec.Command("go", "test", "-mod=mod", "./...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ejected module go test: %v\n%s", err, out)
	}
}

func TestEjectInlineCoexistsWithPurego(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("inline coexistence is proven and gated on darwin")
	}
	repo := repoRoot(t)
	dir := t.TempDir()
	puregoVersion := "v0.11.0-alpha.6"
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/inlinecoexist\n\ngo 1.25.0\n\nrequire github.com/ebitengine/purego "+puregoVersion+"\n")

	err := run(options{
		src:           repo,
		mod:           repo,
		out:           filepath.Join(dir, "internal", "ffi"),
		pkg:           "ffi",
		mode:          "inline",
		prefix:        "forkffi_",
		puregoVersion: puregoVersion,
		withWrappers:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertInlineZeroDep(t, filepath.Join(dir, "internal", "ffi"))
	assertPrefixedDynamicImport(t, filepath.Join(dir, "internal", "ffi", "vendor_dlfcn_darwin.go"))

	writeFile(t, filepath.Join(dir, "main.go"), `package main

import (
	"fmt"

	"github.com/ebitengine/purego"
	fork "example.com/inlinecoexist/internal/ffi"
)

func main() {
	h, err := purego.Dlopen("libSystem.dylib", purego.RTLD_NOW)
	if err != nil {
		panic(err)
	}
	pow, err := fork.Open("libSystem.dylib")
	if err != nil {
		panic(err)
	}
	fn, err := fork.Sym(pow, "powf")
	if err != nil {
		panic(err)
	}
	fmt.Printf("purego=%v fork=%v\n", h != 0, fork.Call0Float32x2(fn, 2, 10))
}
`)
	cmd := exec.Command("go", "run", "-mod=mod", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inline coexistence failed: %v\n%s", err, out)
	}
	if got := string(out); !strings.Contains(got, "purego=true fork=1024") {
		t.Fatalf("inline coexistence output = %q, want purego=true fork=1024", got)
	}
}

func assertInlineZeroDep(t *testing.T, dir string) {
	t.Helper()
	fragment, err := os.ReadFile(filepath.Join(dir, "go.mod.fragment"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fragment), "require github.com/ebitengine/purego") {
		t.Fatalf("inline go.mod.fragment mentions purego:\n%s", fragment)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), `"github.com/ebitengine/purego"`) {
			t.Fatalf("%s imports purego in inline mode", e.Name())
		}
	}
}

// TestEjectedDispatchReentrancySafe guards against re-introducing the pooled
// dispatch (Finding B): a sync.Pool-backed shared *syscallArgs corrupts Go->C->Go
// reentrant calls because the trampoline writes results into a struct a nested call
// has already recycled. Both ejected dispatch files must use a per-call local that
// escapes to the heap (runtime_cgocall not //go:noescape), never a pool.
func TestEjectedDispatchReentrancySafe(t *testing.T) {
	repo := repoRoot(t)
	puregoVersion := "v0.11.0-alpha.6"

	for _, tc := range []struct {
		mode, prefix, file string
	}{
		{"linkname", "", "dispatch_purego.go"},
		{"inline", "ejt_", "dispatch_inline.go"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "ffi")
			if err := run(options{
				src:           repo,
				mod:           repo,
				out:           out,
				pkg:           "ffi",
				mode:          tc.mode,
				prefix:        tc.prefix,
				puregoVersion: puregoVersion,
			}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(out, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			src := string(data)
			for _, bad := range []string{"sync.Pool", "argsPool"} {
				if strings.Contains(src, bad) {
					t.Errorf("%s ejected %s contains %q; dispatch must be a heap-escaping per-call local, not pooled (Finding B)", tc.mode, tc.file, bad)
				}
			}
			// A //go:noescape pragma on runtime_cgocall keeps the struct on the
			// stack, which corrupts under a stack move (see dispatch_purego.go).
			// Match the directive as a full line, not the word in explanatory prose.
			for _, line := range strings.Split(src, "\n") {
				if strings.TrimSpace(line) == "//go:noescape" {
					t.Errorf("%s ejected %s has a //go:noescape pragma; runtime_cgocall must let its arg escape to the heap (Finding B)", tc.mode, tc.file)
				}
			}
			if !strings.Contains(src, "s := syscallArgs{") {
				t.Errorf("%s ejected %s: dispatch is not a per-call local (want `s := syscallArgs{`)", tc.mode, tc.file)
			}
			if !strings.Contains(src, "unsafe.Pointer(&s)") {
				t.Errorf("%s ejected %s: trampoline is not passed the address of the per-call local (want unsafe.Pointer(&s))", tc.mode, tc.file)
			}
		})
	}
}

// TestEjectedFakecgoAssert checks that linkname mode emits a build-tagged assertion
// making the cgo=0 fakecgo dependency explicit: a //go:build !cgo file that links
// runtime.iscgo and fails at init if fakecgo did not bootstrap.
func TestEjectedFakecgoAssert(t *testing.T) {
	repo := repoRoot(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "ffi")
	if err := run(options{
		src:           repo,
		mod:           repo,
		out:           out,
		pkg:           "ffi",
		mode:          "linkname",
		puregoVersion: "v0.11.0-alpha.6",
	}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(out, "fakecgo_assert.go"))
	if err != nil {
		t.Fatalf("linkname mode did not emit fakecgo_assert.go: %v", err)
	}
	src := string(data)

	// The assert must be cgo=0 only — under cgo=1 the real cgocall bootstrap runs.
	if !hasBuildLine(src, "//go:build !cgo") {
		t.Errorf("fakecgo_assert.go missing //go:build !cgo tag:\n%s", src)
	}
	if !strings.Contains(src, "//go:linkname ejectedIsCgo runtime.iscgo") {
		t.Error("fakecgo_assert.go does not link runtime.iscgo, so it cannot detect a missing fakecgo bootstrap")
	}
	if !strings.Contains(src, "func init()") || !strings.Contains(src, "panic(") {
		t.Error("fakecgo_assert.go does not panic at init when the bootstrap is absent")
	}
	if !strings.Contains(src, "package ffi") {
		t.Error("fakecgo_assert.go is not in the ejected package")
	}
}

// TestEjectedInlineCgoZeroStub checks that inline mode emits a //go:build !cgo stub
// that panics at init, since inline mode does not vendor fakecgo and cannot run under
// CGO_ENABLED=0.
func TestEjectedInlineCgoZeroStub(t *testing.T) {
	repo := repoRoot(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "ffi")
	if err := run(options{
		src:           repo,
		mod:           repo,
		out:           out,
		pkg:           "ffi",
		mode:          "inline",
		prefix:        "ejt_",
		puregoVersion: "v0.11.0-alpha.6",
	}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(out, "vendor_cgo0_stub.go"))
	if err != nil {
		t.Fatalf("inline mode did not emit vendor_cgo0_stub.go: %v", err)
	}
	src := string(data)
	if !hasBuildLine(src, "//go:build !cgo") {
		t.Errorf("vendor_cgo0_stub.go missing //go:build !cgo tag:\n%s", src)
	}
	if !strings.Contains(src, "func init()") || !strings.Contains(src, "panic(") {
		t.Error("vendor_cgo0_stub.go does not panic at init under cgo=0")
	}
	if !strings.Contains(src, "linkname mode") {
		t.Error("vendor_cgo0_stub.go panic does not point to linkname mode as the cgo=0 path")
	}
}

// hasBuildLine reports whether src contains line as a full trimmed line (not as a
// substring of prose).
func hasBuildLine(src, line string) bool {
	for _, l := range strings.Split(src, "\n") {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}

func assertPrefixedDynamicImport(t *testing.T, name string) {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "//go:cgo_import_dynamic forkffi_purego_dlopen dlopen ") {
		t.Fatalf("dynamic import local alias was not prefixed correctly:\n%s", text)
	}
	if strings.Contains(text, "forkffi_dlopen \"/usr/lib") {
		t.Fatalf("dynamic import real C symbol was prefixed:\n%s", text)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}
