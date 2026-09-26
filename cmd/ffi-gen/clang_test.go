package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// writeHeader writes src to a temp .h file and returns its path.
func writeHeader(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "lib.h")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// requireClang skips the test when clang is not installed.
func requireClang(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not on PATH")
	}
}

func TestParseHeader(t *testing.T) {
	requireClang(t)
	// Use non-libc names: shadowing a builtin (powf, memcmp, ...) makes clang emit
	// its own name-less builtin prototype, which is a confusing test artifact.
	const header = `
float my_powf(float x, float y);
double my_ldexp(double x, int n);
int my_cmp(const void *a, const void *b, unsigned long n);
void my_free(void *p);
`
	path := writeHeader(t, header)
	specs, skips, err := parseHeader(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(skips) != 0 {
		t.Fatalf("unexpected skips: %+v", skips)
	}
	code, err := generate("libc", specs)
	if err != nil {
		t.Fatal(err)
	}
	src := string(code)
	for _, want := range []string{
		"func MyPowf(fn uintptr, x float32, y float32) float32 {",
		"ffi.CallFloat(fn, 2, &args, 3)", // both floats
		"func MyLdexp(fn uintptr, x float64, n int32) float64 {",
		"ffi.CallFloatWidths(fn, 2, &args, 1, ffi.Width4<<(2*1))", // only x is float; n is a C int
		"func MyCmp(fn uintptr, a uintptr, b uintptr, n uint64) int32 {",
		"ffi.Call(fn, 3, &args, 0)", // pointers -> uintptr, no floats
		"func MyFree(fn uintptr, p uintptr) {",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("generated code missing %q\n---\n%s", want, src)
		}
	}
}

// TestParseHeaderOnlySymbols checks -symbols narrowing and that only functions
// declared in the target header (not the included one) are generated.
func TestParseHeaderOnlySymbols(t *testing.T) {
	requireClang(t)
	dir := t.TempDir()
	other := filepath.Join(dir, "other.h")
	if err := os.WriteFile(other, []byte("int other_fn(int x);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	main := filepath.Join(dir, "lib.h")
	if err := os.WriteFile(main, []byte(`#include "other.h"`+"\nfloat a(float x);\nfloat b(float x);\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	specs, _, err := parseHeader(main, nil, []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 1 || specs[0].name != "A" {
		t.Fatalf("want only [A], got %+v", specs)
	}

	// other_fn comes from an included header and must not appear even with no filter.
	all, _, err := parseHeader(main, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if s.name == "other_fn" {
			t.Fatalf("included-header function other_fn leaked into output: %+v", all)
		}
	}
}

// TestParseHeaderSkipsUnsupported checks that a by-value struct argument is
// skipped with a reason rather than aborting the whole header.
func TestParseHeaderSkipsUnsupported(t *testing.T) {
	requireClang(t)
	const header = `
struct point { double x, y; };
double norm(struct point p);
double good(double x);
`
	path := writeHeader(t, header)
	specs, skips, err := parseHeader(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 1 || specs[0].name != "Good" {
		t.Fatalf("want only [Good], got %+v", specs)
	}
	if len(skips) != 1 || skips[0].name != "norm" || !strings.Contains(skips[0].reason, "by value") {
		t.Fatalf("want norm skipped by-value, got %+v", skips)
	}
}

// TestParseHeaderSkipsVariadic checks that a variadic declaration is skipped
// rather than lowered to its fixed parameters. Lowering would emit a wrapper that
// looks like a complete binding but can never pass a variadic argument, and on the
// System V amd64 ABI a floating-point one is not callable through ffi at all.
//
// The fixed-arity declaration alongside it is the positive control: it proves the
// header parsed and that the variadic skip is the check firing, not a parse
// failure dropping both.
func TestParseHeaderSkipsVariadic(t *testing.T) {
	requireClang(t)
	const header = `
int my_logf(const char *fmt, ...);
int my_log1(const char *msg);
`
	path := writeHeader(t, header)
	specs, skips, err := parseHeader(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 1 || specs[0].name != "MyLog1" {
		t.Fatalf("want only [MyLog1], got %+v", specs)
	}
	if len(skips) != 1 || skips[0].name != "my_logf" || !strings.Contains(skips[0].reason, "variadic") {
		t.Fatalf("want my_logf skipped as variadic, got %+v", skips)
	}
}

// TestParseHeaderMissingSymbol checks a requested-but-absent symbol errors.
func TestParseHeaderMissingSymbol(t *testing.T) {
	requireClang(t)
	path := writeHeader(t, "float a(float x);\n")
	_, _, err := parseHeader(path, nil, []string{"nope"})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("want not-found error, got %v", err)
	}
}

func TestGoType(t *testing.T) {
	cases := []struct{ in, want string }{
		{"float", "float32"},
		{"double", "float64"},
		{"int", "int32"},
		{"unsigned long", "uint64"},
		{"const char *", "uintptr"},
		{"void *", "uintptr"},
		{"int *", "uintptr"},
		{"size_t", "uintptr"},
		{"void", "void"},
		{"int[4]", "uintptr"},
	}
	for _, c := range cases {
		got, err := goType(c.in)
		if err != nil {
			t.Errorf("goType(%q) error: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("goType(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if _, err := goType("struct foo"); err == nil {
		t.Error("goType(struct foo) should reject by-value struct")
	}
}

func TestExportName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"powf", "Powf"},
		{"my_powf", "MyPowf"},
		{"SDL_Init", "SDLInit"},
		{"_private", "Private"},
		{"a__b", "AB"},
		{"", ""},
	}
	for _, c := range cases {
		if got := exportName(c.in); got != c.want {
			t.Errorf("exportName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
