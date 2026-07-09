package main

import (
	"bytes"
	"go/format"
	"strings"
	"testing"
)

// TestDefaultConfigValid asserts the built-in config passes its own validation, so
// a plain `ffi-callgen` run never trips the guardrails.
func TestDefaultConfigValid(t *testing.T) {
	cfg := defaultConfig
	resolve(&cfg)
	if err := validate(cfg); err != nil {
		t.Fatalf("defaultConfig is invalid: %v", err)
	}
}

// TestExpandNames checks the wrapper naming scheme for one wrapper of each family,
// which is the package's public API surface.
func TestExpandNames(t *testing.T) {
	cfg := defaultConfig
	resolve(&cfg)
	got := map[string]bool{}
	for _, w := range expand(cfg) {
		got[w.Name] = true
	}
	for _, name := range []string{
		"Call0", "Call10", "Call13",
		"Call2Float32x1", "Call8Float32x1", "Call2Float64x1",
		"Call0Float32x2", "Call4Float64x2",
		"Call1InterleavedFloat32x1", "Call2InterleavedFloat64x1",
	} {
		if !got[name] {
			t.Errorf("expected wrapper %s in defaultConfig expansion, missing", name)
		}
	}
}

func TestTemplateLocalPackage(t *testing.T) {
	cfg := config{MaxIntArgs: 1, Patterns: []pattern{{Name: "IntOnly", MaxInts: -1}}}
	resolve(&cfg)
	var buf bytes.Buffer
	err := tmpl.Execute(&buf, output{
		Package:  "ffi",
		Wrappers: expand(cfg),
	})
	if err != nil {
		t.Fatal(err)
	}
	src, err := format.Source(buf.Bytes())
	if err != nil {
		t.Fatalf("format: %v\n%s", err, buf.String())
	}
	text := string(src)
	if strings.Contains(text, `"github.com/tmc/ffi"`) {
		t.Fatalf("local package output imports github.com/tmc/ffi:\n%s", text)
	}
	if !strings.Contains(text, "var args [MaxArgs]uintptr") {
		t.Fatalf("local package output does not use local MaxArgs:\n%s", text)
	}
	if !strings.Contains(text, "Call(fn, 1, &args, 0)") {
		t.Fatalf("local package output does not call local Call:\n%s", text)
	}
}

// TestBuildMaskAndArgs checks the argument layout and float mask for the two shapes
// most easily gotten wrong: a trailing float and an interleaved float.
func TestBuildMaskAndArgs(t *testing.T) {
	// Trailing: two ints then one float32 at position 2 -> mask 0b100.
	tp := pattern{Name: "TrailingFloat32x1", NumFloats: 1, FloatBits: 32, Layout: "trailing"}
	w := build(tp, 2)
	if w.Mask != 0b100 {
		t.Errorf("trailing mask = %#b, want 0b100", w.Mask)
	}
	if w.N != 3 || !w.FloatRet || w.Result != "float32" {
		t.Errorf("trailing shape = {N:%d floatRet:%v result:%s}, want {3 true float32}", w.N, w.FloatRet, w.Result)
	}
	// Interleaved: int, float64, int -> float at position 1, mask 0b10.
	ip := pattern{Name: "InterleavedFloat64x1", NumFloats: 1, FloatBits: 64, Layout: "interleaved"}
	w = build(ip, 2)
	if w.Mask != 0b10 {
		t.Errorf("interleaved mask = %#b, want 0b10", w.Mask)
	}
	if w.Params[1].Type != "float64" || !w.Params[1].Float {
		t.Errorf("interleaved param[1] = %+v, want a float64 float arg", w.Params[1])
	}
}

// TestResultKind checks the resultKind field: the default keeps float-bearing
// patterns float-returning, and resultKind "int" makes a float-argument wrapper
// return an integer (handle) — float scalar in, handle out — the mlx-array shape.
func TestResultKind(t *testing.T) {
	// Default: a trailing-float pattern returns its native float.
	def := build(pattern{Name: "F", NumFloats: 1, FloatBits: 32, Layout: "trailing"}, 4)
	if !def.FloatRet || def.Result != "float32" {
		t.Errorf("default float pattern = {floatRet:%v result:%s}, want {true float32}", def.FloatRet, def.Result)
	}
	// resultKind "int" on the same shape: float arg still encoded, integer result.
	h := build(pattern{Name: "H", NumFloats: 1, FloatBits: 32, Layout: "trailing", ResultKind: "int"}, 4)
	if h.FloatRet || h.Result != "uintptr" {
		t.Errorf("handle pattern = {floatRet:%v result:%s}, want {false uintptr}", h.FloatRet, h.Result)
	}
	// The float argument is still present and masked (position 4 for 4 ints + 1 float).
	if h.Mask != 0b10000 || h.N != 5 || !h.Params[4].Float {
		t.Errorf("handle shape = {mask:%#b N:%d floatParam:%v}, want {0b10000 5 true}", h.Mask, h.N, h.Params[4].Float)
	}
	// Emitted body must call Call (integer result) and return uintptr(r1), not CallFloat.
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, output{Package: "ffi", Wrappers: []wrapper{h}}); err != nil {
		t.Fatal(err)
	}
	src, err := format.Source(buf.Bytes())
	if err != nil {
		t.Fatalf("format: %v\n%s", err, buf.String())
	}
	text := string(src)
	if strings.Contains(text, "CallFloat(") {
		t.Errorf("handle wrapper calls CallFloat, want integer-result Call:\n%s", text)
	}
	if !strings.Contains(text, "r1, _, _ := Call(fn, 5, &args, 0b10000)") {
		t.Errorf("handle wrapper does not call the integer-result Call:\n%s", text)
	}
	if !strings.Contains(text, "math.Float32bits(f1)") {
		t.Errorf("handle wrapper does not encode the float argument:\n%s", text)
	}
	if !strings.Contains(text, "return uintptr(r1)") {
		t.Errorf("handle wrapper does not return the integer handle:\n%s", text)
	}
	// "void" discards the result.
	v := build(pattern{Name: "V", ResultKind: "void"}, 2)
	if v.Result != "" {
		t.Errorf("void pattern result = %q, want empty", v.Result)
	}
}

// TestCheckMasks verifies the generator's float-mask self-check: every wrapper
// the default config expands passes, and a corrupted mask (the M9 hazard: a float
// argument whose position bit is unset, so it would land in an integer register)
// is caught.
func TestCheckMasks(t *testing.T) {
	cfg := defaultConfig
	resolve(&cfg)
	if err := checkMasks(expand(cfg)); err != nil {
		t.Fatalf("defaultConfig expansion has a bad float mask: %v", err)
	}

	// A correct wrapper: two ints then a trailing float32 -> bit 2 set.
	good := build(pattern{Name: "F", NumFloats: 1, FloatBits: 32, Layout: "trailing"}, 2)
	if good.Mask != 0b100 {
		t.Fatalf("precondition: good mask = %#b, want 0b100", good.Mask)
	}
	if err := checkMasks([]wrapper{good}); err != nil {
		t.Fatalf("checkMasks rejected a correct wrapper: %v", err)
	}

	// Corrupt it: clear the float's position bit. checkMasks must catch it.
	bad := good
	bad.Mask = 0
	if err := checkMasks([]wrapper{bad}); err == nil {
		t.Fatal("checkMasks accepted a wrapper whose float mask omits the float argument")
	}

	// An extra bit with no matching float argument is also a mismatch.
	extra := good
	extra.Mask = 0b110
	if err := checkMasks([]wrapper{extra}); err == nil {
		t.Fatal("checkMasks accepted a wrapper whose mask sets a bit at a non-float position")
	}
}

// TestPuregoTarget checks the -target purego backend: integer and trailing-float
// shapes emit calls to purego's SyscallN / Syscall<N>Float<W>x1 entry points with no
// ffi dependency, and shapes purego cannot express are rejected before emission.
func TestPuregoTarget(t *testing.T) {
	render := func(t *testing.T, ws []wrapper) string {
		t.Helper()
		var buf bytes.Buffer
		if err := puregoTmpl.Execute(&buf, output{
			Package:      "pgcalls",
			Target:       "purego",
			PuregoImport: "github.com/ebitengine/purego",
			Wrappers:     ws,
		}); err != nil {
			t.Fatal(err)
		}
		src, err := format.Source(buf.Bytes())
		if err != nil {
			t.Fatalf("format: %v\n%s", err, buf.String())
		}
		return string(src)
	}

	// Integer-only: SyscallN, no ffi import, no args array.
	intWrap := build(pattern{Name: "IntOnly", ResultKind: "int"}, 2)
	text := render(t, []wrapper{intWrap})
	if strings.Contains(text, "\"github.com/tmc/ffi\"") {
		t.Errorf("purego output imports ffi:\n%s", text)
	}
	if !strings.Contains(text, "purego.SyscallN(fn, a1, a2)") {
		t.Errorf("integer wrapper does not call purego.SyscallN:\n%s", text)
	}
	if strings.Contains(text, "[MaxArgs]uintptr") {
		t.Errorf("purego wrapper builds an args array; it should call positionally:\n%s", text)
	}

	// Trailing float32 handle: Syscall2Float32x1, integer result.
	floatWrap := build(pattern{Name: "H", NumFloats: 1, FloatBits: 32, Layout: "trailing", ResultKind: "int"}, 2)
	text = render(t, []wrapper{floatWrap})
	if !strings.Contains(text, "purego.Syscall2Float32x1(fn, a1, a2, f1)") {
		t.Errorf("float wrapper does not call the purego float entry point:\n%s", text)
	}
	if !strings.Contains(text, "return uintptr(r1)") {
		t.Errorf("float wrapper does not return the integer handle:\n%s", text)
	}

	// Reject: an interleaved float with an integer after it (ni=2 puts a2 past the
	// float) has no purego entry point.
	inter := build(pattern{Name: "I", MinInts: 2, NumFloats: 1, FloatBits: 32, Layout: "interleaved", ResultKind: "int"}, 2)
	if inter.Params[len(inter.Params)-1].Float {
		t.Fatal("precondition: interleaved ni=2 should not end in the float")
	}
	if err := checkPuregoShapes([]wrapper{inter}); err == nil {
		t.Error("checkPuregoShapes accepted an interleaved float shape purego cannot express")
	}
	// Reject: a float-returning wrapper (purego's float family returns an int).
	fret := build(pattern{Name: "F", NumFloats: 1, FloatBits: 32, Layout: "trailing"}, 1)
	if err := checkPuregoShapes([]wrapper{fret}); err == nil {
		t.Error("checkPuregoShapes accepted a float-returning wrapper")
	}
}

// TestValidateRejects covers the guardrails that stop an unrepresentable shape from
// generating a miscalling wrapper.
func TestValidateRejects(t *testing.T) {
	tests := []struct {
		name string
		cfg  config
		want string
	}{
		{"no patterns", config{MaxIntArgs: 4}, "no patterns"},
		{"bad float width", config{MaxIntArgs: 4, Patterns: []pattern{
			{Name: "X", NumFloats: 1, FloatBits: 16, Layout: "trailing"},
		}}, "floatBits must be 32 or 64"},
		{"too many floats", config{MaxIntArgs: 4, Patterns: []pattern{
			{Name: "X", NumFloats: 9, FloatBits: 32, Layout: "trailing"},
		}}, "exceeds the maximum"},
		{"unknown layout", config{MaxIntArgs: 4, Patterns: []pattern{
			{Name: "X", NumFloats: 1, FloatBits: 32, Layout: "sideways"},
		}}, "unknown layout"},
		{"interleaved needs an int", config{MaxIntArgs: 4, Patterns: []pattern{
			{Name: "X", MinInts: 0, NumFloats: 1, FloatBits: 32, Layout: "interleaved"},
		}}, "at least 1 integer"},
		{"total over MaxArgs", config{MaxIntArgs: 32, Patterns: []pattern{
			{Name: "X", MinInts: 32, MaxInts: 32, NumFloats: 2, FloatBits: 64, Layout: "trailing"},
		}}, "exceeds ffi.MaxArgs"},
		{"unknown resultKind", config{MaxIntArgs: 4, Patterns: []pattern{
			{Name: "X", MinInts: 0, MaxInts: -1, ResultKind: "handle"},
		}}, "unknown resultKind"},
		{"float result needs a float arg", config{MaxIntArgs: 4, Patterns: []pattern{
			{Name: "X", MinInts: 0, MaxInts: -1, ResultKind: "float"},
		}}, "resultKind float needs a float argument"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.cfg
			resolve(&cfg)
			err := validate(cfg)
			if err == nil {
				t.Fatalf("validate accepted an invalid config, want error containing %q", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("validate error = %q, want it to contain %q", err, tt.want)
			}
		})
	}
}
