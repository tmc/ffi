package main

import (
	"strings"
	"testing"
)

func TestParseAndGenerate(t *testing.T) {
	specs, err := parseSpecs("Powf(x, y float32) float32\nLdexp(x float64, n int) float64\nMemset(dst uintptr, c int, n uintptr)\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 3 {
		t.Fatalf("got %d specs, want 3", len(specs))
	}
	code, err := generate("mymath", specs)
	if err != nil {
		t.Fatal(err)
	}
	src := string(code)
	for _, want := range []string{
		"package mymath",
		"func Powf(fn uintptr, x float32, y float32) float32 {",
		"args[0] = uintptr(math.Float32bits(x))",
		"ffi.CallFloat(fn, 2, &args, 3)", // both float positions: mask 0b11 = 3
		"return math.Float32frombits(uint32(rf1))",
		"func Ldexp(fn uintptr, x float64, n int) float64 {",
		"args[1] = uintptr(n)",           // int slot, no conversion helper
		"ffi.CallFloat(fn, 2, &args, 1)", // only position 0 is float: mask 0b1 = 1
		"func Memset(fn uintptr, dst uintptr, c int, n uintptr) {",
		"ffi.Call(fn, 3, &args, 0)", // no floats, void result
	} {
		if !strings.Contains(src, want) {
			t.Errorf("generated code missing %q\n---\n%s", want, src)
		}
	}
}

// TestWidths checks that a signature with an integer argument narrower than 8
// bytes passes its widths, and that one without keeps the plain entry points.
// Float positions are left at Width8: they never reach the stack.
func TestWidths(t *testing.T) {
	tests := []struct {
		name, spec, want string
	}{
		{"wide", "F(a int64, b uintptr, c int, d float32) int64", "ffi.Call(fn, 4, &args, 8)"},
		{"float wide", "F(a int64, b float32) float32", "ffi.CallFloat(fn, 2, &args, 2)"},
		{"void", "F(a int32)", "ffi.CallWidths(fn, 1, &args, 0, ffi.Width4<<(2*0))"},
		{"float result", "F(a float64, b uint16) float64", "ffi.CallFloatWidths(fn, 2, &args, 1, ffi.Width2<<(2*1))"},
		{
			"stack",
			"F(a1, a2, a3, a4, a5, a6, a7, a8 int64, x int32, y int16, z uint8, w int64) int64",
			"ffi.CallWidths(fn, 12, &args, 0, ffi.Width4<<(2*8)|ffi.Width2<<(2*9)|ffi.Width1<<(2*10))",
		},
		{
			"all codes",
			"F(a int8, b uint8, c int16, d uint16, e int32, f uint32) int64",
			"ffi.Width1<<(2*0)|ffi.Width1<<(2*1)|ffi.Width2<<(2*2)|ffi.Width2<<(2*3)|ffi.Width4<<(2*4)|ffi.Width4<<(2*5))",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			specs, err := parseSpecs(tt.spec)
			if err != nil {
				t.Fatal(err)
			}
			code, err := generate("p", specs)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(code), tt.want) {
				t.Errorf("generated code missing %q\n---\n%s", tt.want, code)
			}
		})
	}
}

// TestIntegerOnlyOmitsMath checks that a spec with no float arguments or
// results generates no math import; an unused import would not compile.
func TestIntegerOnlyOmitsMath(t *testing.T) {
	specs, err := parseSpecs("Memset(dst uintptr, c int, n uintptr) uintptr\n")
	if err != nil {
		t.Fatal(err)
	}
	code, err := generate("intonly", specs)
	if err != nil {
		t.Fatal(err)
	}
	src := string(code)
	if strings.Contains(src, `"math"`) {
		t.Errorf("integer-only spec imports math:\n---\n%s", src)
	}
	if !strings.Contains(src, `import "github.com/tmc/ffi"`) {
		t.Errorf("generated code missing ffi import\n---\n%s", src)
	}
}

// TestSharedType checks the "x, y float32" shared-type parameter form.
func TestSharedType(t *testing.T) {
	specs, err := parseSpecs("F(a, b, c float64) float64\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := specs[0].params; len(got) != 3 ||
		got[0].typ != "float64" || got[1].typ != "float64" || got[2].typ != "float64" {
		t.Fatalf("shared-type parse wrong: %+v", got)
	}
}

func TestFailClosed(t *testing.T) {
	cases := []struct {
		name, spec, wantErr string
	}{
		{"too many floats", "F(a, b, c, d, e, f, g, h, i float64)", "exceeds the maximum of 8"},
		{"unsupported type", "F(s string)", "unsupported type"},
		{"unsupported result", "F(x int) string", "unsupported type"},
		{"no type", "F(x)", "no type"},
		{"no signature", "# comment only\n", "no signatures"},
		{"malformed", "not a signature", "expected Name"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseSpecs(c.spec)
			if err == nil {
				t.Fatalf("%s: expected error, got none", c.name)
			}
			if !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("%s: error = %q, want substring %q", c.name, err, c.wantErr)
			}
		})
	}
}
