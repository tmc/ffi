// Ffi-gen generates typed, zero-allocation wrappers over github.com/tmc/ffi's
// Call and CallFloat. A wrapper takes real Go argument types (so callers never
// touch math.Float32bits or a float-position mask), places each argument in the
// integer or floating-point slot its type requires, and returns the typed result.
//
// Usage:
//
//	ffi-gen -pkg mymath -o wrappers.go spec.txt
//
// Each non-empty, non-comment line of the spec declares one wrapper as a Go-like
// signature:
//
//	Powf(x, y float32) float32
//	Ldexp(x float64, n int) float64
//	Memcmp(a, b uintptr, n int) int32
//
// The first parameter of every generated wrapper is the C function pointer (fn
// uintptr, from ffi.Sym); the spec parameters follow. Supported types:
//
//	integer slot: int, int8..int64, uint, uint8..uint64, uintptr, bool
//	float slot:   float32, float64
//	result:       any of the above, or empty for no result
//
// ffi-gen is fail-closed: it refuses signatures it cannot express correctly (more
// than 8 floating-point arguments, or more than ffi.MaxArgs total), so a caller is
// never handed a silently-miscalling wrapper.
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	pkg := flag.String("pkg", "", "package name for the generated file (required)")
	out := flag.String("o", "", "output file (default stdout)")
	flag.Parse()
	if *pkg == "" || flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: ffi-gen -pkg NAME [-o FILE] SPEC")
		os.Exit(2)
	}
	src, err := os.ReadFile(flag.Arg(0))
	if err != nil {
		fatal(err)
	}
	specs, err := parseSpecs(string(src))
	if err != nil {
		fatal(err)
	}
	code, err := generate(*pkg, specs)
	if err != nil {
		fatal(err)
	}
	if *out == "" {
		os.Stdout.Write(code)
		return
	}
	if err := os.WriteFile(*out, code, 0o644); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "ffi-gen:", err)
	os.Exit(1)
}
