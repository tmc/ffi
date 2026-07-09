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
