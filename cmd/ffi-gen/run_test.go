package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// srcStackArgs takes eight integer register arguments and then narrow stack
// arguments, which Apple arm64 packs at their natural size. The first argument
// selects which received value to return, so the test checks each one.
const srcStackArgs = `
#include <stdint.h>
int64_t stack_ints(int64_t sel, int64_t a2, int64_t a3, int64_t a4,
                   int64_t a5, int64_t a6, int64_t a7, int64_t a8,
                   int32_t s1, int16_t s2, uint8_t s3, int64_t s4) {
	int64_t v[] = {a2+a3+a4+a5+a6+a7+a8, s1, s2, s3, s4};
	return v[sel];
}
double stack_floats(int64_t sel, int64_t a2, int64_t a3, int64_t a4,
                    int64_t a5, int64_t a6, int64_t a7, int64_t a8,
                    float f1, int16_t s1, double f2, uint8_t s2, int32_t s3) {
	double v[] = {a2+a3+a4+a5+a6+a7+a8, f1, s1, f2, s2, s3};
	return v[sel];
}
`

const specStackArgs = `
StackInts(sel, a2, a3, a4, a5, a6, a7, a8 int64, s1 int32, s2 int16, s3 uint8, s4 int64) int64
StackFloats(sel, a2, a3, a4, a5, a6, a7, a8 int64, f1 float32, s1 int16, f2 float64, s2 uint8, s3 int32) float64
`

const mainStackArgs = `package main

import (
	"fmt"
	"os"

	"github.com/tmc/ffi"
)

func main() {
	h, err := ffi.Open(os.Args[1])
	if err != nil {
		panic(err)
	}
	ints, err := ffi.Sym(h, "stack_ints")
	if err != nil {
		panic(err)
	}
	floats, err := ffi.Sym(h, "stack_floats")
	if err != nil {
		panic(err)
	}
	for sel := int64(0); sel < 5; sel++ {
		fmt.Println(StackInts(ints, sel, 2, 3, 4, 5, 6, 7, 8, -2, -3, 200, -5))
	}
	for sel := int64(0); sel < 6; sel++ {
		fmt.Println(StackFloats(floats, sel, 2, 3, 4, 5, 6, 7, 8, 1.5, -7, 2.25, 9, -11))
	}
}
`

// TestRunStackArgs builds a wrapper for signatures with narrow arguments past the
// integer registers and calls a C library through it. On darwin/arm64 that is
// correct only if the wrapper passes the argument widths.
//
// The generated code imports github.com/tmc/ffi, which this module does not
// depend on, so the test builds it in a temporary workspace with the enclosing
// ffi checkout. It skips outside that checkout.
func TestRunStackArgs(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a Go program")
	}
	if runtime.GOOS == "windows" {
		t.Skip("C fixture is built as a Unix shared library")
	}
	for _, tool := range []string{"go", "cc"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if mod, err := os.ReadFile(filepath.Join(root, "go.mod")); err != nil || !strings.HasPrefix(string(mod), "module github.com/tmc/ffi\n") {
		t.Skip("not inside a github.com/tmc/ffi checkout")
	}

	// Resolve the temporary directory: on macOS it is behind a symlink, and go
	// matches the working directory against go.work by its real path.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lib := buildLib(t, srcStackArgs)
	specs, err := parseSpecs(specStackArgs)
	if err != nil {
		t.Fatal(err)
	}
	code, err := generate("main", specs)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"wrappers.go": string(code),
		"main.go":     mainStackArgs,
		"go.mod":      "module widthtest\n\ngo 1.25.0\n",
		"go.work":     "go 1.25.0\n\nuse (\n\t.\n\t" + root + "\n)\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command("go", "run", ".", lib)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK="+filepath.Join(dir, "go.work"), "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run: %v\n%s\n---\n%s", err, out, code)
	}
	const want = "35\n-2\n-3\n200\n-5\n" + "35\n1.5\n-7\n2.25\n9\n-11\n"
	if string(out) != want {
		t.Errorf("output:\n%s\nwant:\n%s", out, want)
	}
}

// buildLib compiles src into a shared library and returns its path.
func buildLib(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	c := filepath.Join(dir, "lib.c")
	if err := os.WriteFile(c, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	lib := filepath.Join(dir, "lib"+ext)
	args := []string{"-shared", "-fPIC", "-o", lib, c}
	if runtime.GOOS == "darwin" {
		// Match the architecture of the Go toolchain, which may differ from cc's
		// default under Rosetta.
		arch := runtime.GOARCH
		if arch == "amd64" {
			arch = "x86_64"
		}
		args = append([]string{"-arch", arch}, args...)
	}
	if out, err := exec.Command("cc", args...).CombinedOutput(); err != nil {
		t.Fatalf("cc: %v\n%s", err, out)
	}
	return lib
}
