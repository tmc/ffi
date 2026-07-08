//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffi_test

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/tmc/ffi"
)

// Example calls a C function with a mixed integer/float signature — the case
// purego.SyscallN cannot express — and allocates nothing per call.
func Example() {
	// Build a tiny C library: int64_t scale(int64_t n, float f) { return n*(int64_t)f; }
	dir, _ := os.MkdirTemp("", "ffi-example")
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "lib.c")
	os.WriteFile(src, []byte(`
#include <stdint.h>
int64_t scale(int64_t n, float f) { return n * (int64_t)f; }
`), 0o644)
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	lib := filepath.Join(dir, "lib"+ext)
	if out, err := exec.Command("cc", "-shared", "-fPIC", "-o", lib, src).CombinedOutput(); err != nil {
		fmt.Printf("cc: %v\n%s", err, out)
		return
	}

	h, err := ffi.Open(lib)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer ffi.Close(h)
	scale, err := ffi.Sym(h, "scale")
	if err != nil {
		fmt.Println(err)
		return
	}

	// scale(21, 2.0) == 42; position 1 is a float.
	var args [ffi.MaxArgs]uintptr
	args[0] = 21
	args[1] = uintptr(math.Float32bits(2.0))
	r1, _, _ := ffi.Call(scale, 2, &args, 1<<1)
	fmt.Println(int64(r1))
	// Output: 42
}
