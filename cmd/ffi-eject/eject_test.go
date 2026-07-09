package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	})
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(dir, "pow_test.go"), `package ejecttest

import (
	"math"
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
	var args [ffi.MaxArgs]uintptr
	args[0] = uintptr(math.Float32bits(2))
	args[1] = uintptr(math.Float32bits(10))
	_, rf1 := ffi.CallFloat(fn, 2, &args, 0b11)
	if got := math.Float32frombits(uint32(rf1)); got != 1024 {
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
