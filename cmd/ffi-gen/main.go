// Ffi-gen generates typed, low-allocation wrappers over github.com/tmc/ffi's
// Call and CallFloat (a wrapper adds nothing over Call's single per-call
// allocation). A wrapper takes real Go argument types (so callers never
// touch math.Float32bits or a float-position mask), places each argument in the
// integer or floating-point slot its type requires, and returns the typed result.
//
// It has two front-ends. Given a spec file, it reads Go-like signatures directly:
//
//	ffi-gen -pkg mymath -o wrappers.go spec.txt
//
// where each non-empty, non-comment line declares one wrapper:
//
//	Powf(x, y float32) float32
//	Ldexp(x float64, n int) float64
//	Memcmp(a, b uintptr, n int) int32
//
// Given a C header, it derives those signatures from the library itself by
// dumping clang's JSON AST (clang must be on PATH):
//
//	ffi-gen -pkg libm -header /usr/include/math.h -o wrappers.go
//	ffi-gen -pkg libm -header math.h -symbols powf,ldexp -I /usr/include -o m.go
//
// Only functions declared in the named header (not in headers it includes) are
// generated; -symbols narrows that to a chosen set. -I adds a clang include path
// and may be repeated.
//
// The first parameter of every generated wrapper is the C function pointer (fn
// uintptr, from ffi.Sym); the signature parameters follow. Supported types:
//
//	integer slot: int, int8..int64, uint, uint8..uint64, uintptr
//	float slot:   float32, float64
//	result:       any of the above, or empty for no result
//
// A wrapper calls ffi.Call or ffi.CallFloat, or ffi.CallWidths or
// ffi.CallFloatWidths with a constant widths mask when an integer parameter is
// narrower than 8 bytes, which darwin/arm64 needs to place stack arguments.
//
// From a header, C pointers and arrays become uintptr and integer/floating-point
// scalars map by width. ffi-gen is fail-closed: it refuses a signature it cannot
// express correctly (more than 8 floating-point arguments, more than ffi.MaxArgs
// total, a struct passed by value, or a variadic declaration — a wrapper has no
// fixed arity to give it) rather than emit a miscalling wrapper. In
// header mode an unsupported function is skipped with a reason on stderr; in spec
// mode it is an error, since the caller wrote it by hand.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

// includePaths collects repeated -I flags.
type includePaths []string

func (p *includePaths) String() string { return strings.Join(*p, " ") }

func (p *includePaths) Set(v string) error {
	*p = append(*p, v)
	return nil
}

func main() {
	pkg := flag.String("pkg", "", "package name for the generated file (required)")
	out := flag.String("o", "", "output file (default stdout)")
	header := flag.String("header", "", "C header to parse via clang (instead of a spec file)")
	symbols := flag.String("symbols", "", "comma-separated function names to generate (header mode; default all)")
	var includes includePaths
	flag.Var(&includes, "I", "clang include directory (header mode; repeatable)")
	flag.Parse()

	if *pkg == "" {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	var specs []spec
	var err error
	switch {
	case *header != "":
		if flag.NArg() != 0 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		specs, err = specsFromHeader(*header, includes, splitList(*symbols))
	default:
		if flag.NArg() != 1 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		var src []byte
		src, err = os.ReadFile(flag.Arg(0))
		if err == nil {
			specs, err = parseSpecs(string(src))
		}
	}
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

const usage = "usage:\n" +
	"  ffi-gen -pkg NAME [-o FILE] SPEC\n" +
	"  ffi-gen -pkg NAME -header FILE.h [-symbols a,b] [-I DIR]... [-o FILE]"

// specsFromHeader parses a header and reports any skipped functions on stderr.
func specsFromHeader(header string, includes, symbols []string) ([]spec, error) {
	var clangArgs []string
	for _, dir := range includes {
		clangArgs = append(clangArgs, "-I", dir)
	}
	specs, skips, err := parseHeader(header, clangArgs, symbols)
	if err != nil {
		return nil, err
	}
	for _, s := range skips {
		fmt.Fprintf(os.Stderr, "ffi-gen: skipping %s: %s\n", s.name, s.reason)
	}
	if len(specs) == 0 {
		return nil, fmt.Errorf("no usable functions found in %s", header)
	}
	return specs, nil
}

// splitList splits a comma-separated flag value, trimming spaces and dropping
// empty entries.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "ffi-gen:", err)
	os.Exit(1)
}
