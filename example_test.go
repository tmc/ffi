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
	ccArgs := []string{"-shared", "-fPIC", "-o", lib, src}
	if runtime.GOOS == "darwin" {
		// Under Rosetta the test binary is amd64 while cc defaults to the host's
		// arm64, and dlopen then rejects the library as an incompatible
		// architecture. Name the architecture the binary was built for.
		arch := runtime.GOARCH
		if arch == "amd64" {
			arch = "x86_64"
		}
		ccArgs = append([]string{"-arch", arch}, ccArgs...)
	}
	if out, err := exec.Command("cc", ccArgs...).CombinedOutput(); err != nil {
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

// ExampleRegister calls a C function that takes and returns a struct by value —
// a signature the positional Call funnel cannot express — by binding it to a
// typed Go function with reflection. This path is not allocation-free; use it for
// structs, callbacks, and typed returns, and Call for the zero-allocation hot path.
func ExampleRegister() {
	dir, _ := os.MkdirTemp("", "ffi-register")
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "lib.c")
	os.WriteFile(src, []byte(`
#include <stdint.h>
typedef struct { int64_t x, y; } point;
point shift(point p, int64_t dx, int64_t dy) { point r = { p.x+dx, p.y+dy }; return r; }
`), 0o644)
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	lib := filepath.Join(dir, "lib"+ext)
	ccArgs := []string{"-shared", "-fPIC", "-o", lib, src}
	if runtime.GOOS == "darwin" {
		// Under Rosetta the test binary is amd64 while cc defaults to the host's
		// arm64, and dlopen then rejects the library as an incompatible
		// architecture. Name the architecture the binary was built for.
		arch := runtime.GOARCH
		if arch == "amd64" {
			arch = "x86_64"
		}
		ccArgs = append([]string{"-arch", arch}, ccArgs...)
	}
	if out, err := exec.Command("cc", ccArgs...).CombinedOutput(); err != nil {
		fmt.Printf("cc: %v\n%s", err, out)
		return
	}

	h, err := ffi.Open(lib)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer ffi.Close(h)

	// The Go struct must match the C struct's field layout.
	type point struct{ X, Y int64 }
	var shift func(p point, dx, dy int64) point
	ffi.RegisterLib(&shift, h, "shift")
	fmt.Println(shift(point{3, 4}, 10, 20))
	// Output: {13 24}
}

// ExampleCallWidths passes narrow arguments past the eight integer registers.
// darwin/arm64 packs those at their natural size on the stack, so the call names
// each position's width; elsewhere the widths are ignored and the result is the same.
func ExampleCallWidths() {
	dir, _ := os.MkdirTemp("", "ffi-widths")
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "lib.c")
	os.WriteFile(src, []byte(`
#include <stdint.h>
int64_t tail(int64_t a1, int64_t a2, int64_t a3, int64_t a4,
             int64_t a5, int64_t a6, int64_t a7, int64_t a8,
             int32_t x, int8_t y) { return (int64_t)x*1000 + y; }
`), 0o644)
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	lib := filepath.Join(dir, "lib"+ext)
	ccArgs := []string{"-shared", "-fPIC", "-o", lib, src}
	if runtime.GOOS == "darwin" {
		arch := runtime.GOARCH
		if arch == "amd64" {
			arch = "x86_64"
		}
		ccArgs = append([]string{"-arch", arch}, ccArgs...)
	}
	if out, err := exec.Command("cc", ccArgs...).CombinedOutput(); err != nil {
		fmt.Printf("cc: %v\n%s", err, out)
		return
	}

	h, err := ffi.Open(lib)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer ffi.Close(h)
	tail, err := ffi.Sym(h, "tail")
	if err != nil {
		fmt.Println(err)
		return
	}

	// Positions 8 and 9 are an int32 and an int8, both on the stack.
	var args [ffi.MaxArgs]uintptr
	args[8] = 42
	args[9] = 7
	const widths = ffi.Width4<<(2*8) | ffi.Width1<<(2*9)
	r1, _, _ := ffi.CallWidths(tail, 10, &args, 0, widths)
	fmt.Println(int64(r1))
	// Output: 42007
}
