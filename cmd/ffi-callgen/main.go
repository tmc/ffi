// Ffi-callgen generates the calls package: exported, well-typed wrappers over
// github.com/tmc/ffi's Call and CallFloat, one per fixed argument shape. A wrapper
// adds no allocation over Call's single per-call allocation. A caller who knows a
// C function's shape at compile time (say "two ints then one C float returning a C
// float") calls the matching wrapper — [calls.Call2Float32x1] — and never touches a
// [ffi.MaxArgs] array, a math.Float32bits, or a float-position mask.
//
// The output file (calls.go by default) is driven by a declarative config: each
// [pattern] entry names one family of wrappers and describes its integer-argument
// range, float-argument count and width, layout, and result kind. Built in,
// [defaultConfig] covers ordinary math and libc calls; pass -config to supply your
// own pattern set as JSON instead. To add a shape, add a pattern and re-run. The
// design is ported from ebitengine/purego's genfastfunc.go, retargeted from purego's
// internal RegisterFunc fast path onto ffi's public Call/CallFloat.
//
//	ffi-callgen                        # defaultConfig -> calls.go
//	ffi-callgen -config patterns.json  # custom pattern set
//	ffi-callgen -config patterns.json -o out.go
//
// The JSON config mirrors the config struct, e.g.:
//
//	{
//	  "maxIntArgs": 8,
//	  "patterns": [
//	    {"name": "IntOnly", "maxInts": -1},
//	    {"name": "TrailingFloat64x1", "maxInts": -1, "numFloats": 1, "floatBits": 64, "layout": "trailing"}
//	  ]
//	}
//
// maxInts of -1 means "up to maxIntArgs". Every pattern is validated (float width
// 32 or 64, layout trailing/interleaved, at most 8 floats, at most ffi.MaxArgs=32
// total words) before any code is emitted, so an unrepresentable shape is a clear
// error rather than a miscalling wrapper.
//
// A pattern's optional "resultKind" chooses the wrapper's return: "float" (the
// default for a float-bearing pattern) reads a native float from the FP result
// register; "int" reads an integer word from r1; "void" discards the result. Use
// "int" for a float-argument function that returns an integer or handle — e.g. an
// array constructor taking a float scalar and returning an opaque array handle: the
// float is still encoded into the argument words, but the wrapper returns uintptr.
//
// Wrapper names read <Call><ints>[<Layout>Float<bits>x<count>]:
//
//	Call2                two integer words, integer result
//	Call2Float32x1       two ints then one trailing C float (float32), float result
//	Call1Float64x2       one int then two trailing C doubles (float64)
//	Call2InterleavedFloat32x1  one C float between integer words
//
// The name describes the argument shape; the return type is in the signature, so a
// resultKind "int" wrapper keeps the same name and returns uintptr.
//
// Each wrapper adds no allocation of its own: it fills a stack [ffi.MaxArgs]uintptr,
// encodes float bits inline, and calls Call (integer or void result) or CallFloat
// (float result) with a compile-time-constant argument count and float mask. The one
// allocation the call path makes is the dispatch shadow struct inside ffi (see
// ffi's dispatch_purego.go), shared by every wrapper.
//
// Integer arguments are uintptr words, so a wrapper does not know the C width of
// the argument it passes. That matters on darwin/arm64, where Apple's ABI packs
// arguments past the eighth integer register at their natural size: a wrapper
// with more than eight integer words cannot pass an int32, int16, int8, or bool in
// those positions. Call such a function through ffi.CallWidths, or generate a typed
// wrapper for it with cmd/ffi-gen.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"log"
	"os"
	"regexp"
	"text/template"
)

// maxFloatArgs and maxTotalArgs bound a representable pattern: ffi passes at most 8
// floating-point arguments (the register-file width) and MaxArgs=32 words total.
const (
	maxFloatArgs = 8
	maxTotalArgs = 32 // ffi.MaxArgs
)

// config describes every wrapper family the generator emits. Its JSON form is the
// -config file.
type config struct {
	MaxIntArgs int       `json:"maxIntArgs"` // largest integer-argument count to emit (per pattern)
	Patterns   []pattern `json:"patterns"`   // families to emit, in output order
}

// pattern is one family of wrappers sharing a float shape, expanded across its
// integer-argument range.
type pattern struct {
	Name       string `json:"name"`       // "IntOnly", "TrailingFloat32x1", "InterleavedFloat32x1"
	MinInts    int    `json:"minInts"`    // smallest integer-argument count (0 = from zero)
	MaxInts    int    `json:"maxInts"`    // largest integer-argument count (-1 = config.MaxIntArgs)
	NumFloats  int    `json:"numFloats"`  // float-argument count (0 = integer-only family)
	FloatBits  int    `json:"floatBits"`  // 32 or 64 (0 for integer-only)
	Layout     string `json:"layout"`     // "trailing", "interleaved" ("" for integer-only)
	ResultKind string `json:"resultKind"` // "float" (default when NumFloats>0), "int" (integer/handle result), or "void"
}

// defaultConfig is ported from purego's genfastfunc defaultConfig: the shapes that
// cover ordinary math and libc calls without a combinatorial explosion.
var defaultConfig = config{
	MaxIntArgs: 13,
	Patterns: []pattern{
		{Name: "IntOnly", MinInts: 0, MaxInts: -1, NumFloats: 0},
		{Name: "TrailingFloat32x1", MinInts: 0, MaxInts: -1, NumFloats: 1, FloatBits: 32, Layout: "trailing"},
		{Name: "TrailingFloat64x1", MinInts: 0, MaxInts: -1, NumFloats: 1, FloatBits: 64, Layout: "trailing"},
		{Name: "TrailingFloat32x2", MinInts: 0, MaxInts: -1, NumFloats: 2, FloatBits: 32, Layout: "trailing"},
		{Name: "TrailingFloat64x2", MinInts: 0, MaxInts: -1, NumFloats: 2, FloatBits: 64, Layout: "trailing"},
		{Name: "InterleavedFloat32x1", MinInts: 1, MaxInts: -1, NumFloats: 1, FloatBits: 32, Layout: "interleaved"},
		{Name: "InterleavedFloat64x1", MinInts: 1, MaxInts: -1, NumFloats: 1, FloatBits: 64, Layout: "interleaved"},
	},
}

var packageNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func main() {
	log.SetFlags(0)
	log.SetPrefix("ffi-callgen: ")
	configPath := flag.String("config", "", "JSON pattern config (default: built-in defaultConfig)")
	out := flag.String("o", "calls.go", "output file")
	pkg := flag.String("pkg", "calls", "package name for generated wrappers")
	ffiImport := flag.String("ffi-import", "github.com/tmc/ffi", "ffi import path; empty means use the current package")
	target := flag.String("target", "ffi", "call backend: \"ffi\" (the ffi funnel) or \"purego\" (stock purego syscall entry points, no ffi dependency)")
	puregoImport := flag.String("purego-import", "github.com/ebitengine/purego", "purego import path for -target purego")
	flag.Parse()

	if *target != "ffi" && *target != "purego" {
		log.Fatalf("unknown -target %q (want ffi or purego)", *target)
	}

	cfg := defaultConfig
	if *configPath != "" {
		c, err := loadConfig(*configPath)
		if err != nil {
			log.Fatal(err)
		}
		cfg = c
	}
	resolve(&cfg)
	if err := validate(cfg); err != nil {
		log.Fatal(err)
	}

	if !packageNameRE.MatchString(*pkg) {
		log.Fatalf("invalid package name %q", *pkg)
	}

	var buf bytes.Buffer
	data := output{
		Package:      *pkg,
		FFIImport:    *ffiImport,
		Target:       *target,
		PuregoImport: *puregoImport,
	}
	data.Wrappers = expand(cfg)
	if err := checkMasks(data.Wrappers); err != nil {
		log.Fatal(err)
	}
	if *target == "purego" {
		if err := checkPuregoShapes(data.Wrappers); err != nil {
			log.Fatal(err)
		}
	}
	data.NeedMath = needMath(data.Wrappers)
	activeTmpl := tmpl
	if *target == "purego" {
		activeTmpl = puregoTmpl
	}
	if err := activeTmpl.Execute(&buf, data); err != nil {
		log.Fatalf("template: %v", err)
	}
	src, err := format.Source(buf.Bytes())
	if err != nil {
		log.Fatalf("gofmt: %v\n%s", err, buf.String())
	}
	if err := os.WriteFile(*out, src, 0o644); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
}

// loadConfig reads and decodes a JSON pattern config, rejecting unknown fields so a
// typo is an error rather than a silently ignored key.
func loadConfig(path string) (config, error) {
	f, err := os.Open(path)
	if err != nil {
		return config{}, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var c config
	if err := dec.Decode(&c); err != nil {
		return config{}, fmt.Errorf("parsing %s: %w", path, err)
	}
	return c, nil
}

// resolve expands each pattern's MaxInts == -1 sentinel to the config's MaxIntArgs.
func resolve(cfg *config) {
	for i := range cfg.Patterns {
		if cfg.Patterns[i].MaxInts == -1 {
			cfg.Patterns[i].MaxInts = cfg.MaxIntArgs
		}
	}
}

// validate rejects a config that would produce an unrepresentable or miscalling
// wrapper, before any code is generated.
func validate(cfg config) error {
	if cfg.MaxIntArgs < 0 || cfg.MaxIntArgs > maxTotalArgs {
		return fmt.Errorf("maxIntArgs %d out of range [0, %d]", cfg.MaxIntArgs, maxTotalArgs)
	}
	if len(cfg.Patterns) == 0 {
		return fmt.Errorf("config has no patterns")
	}
	for _, p := range cfg.Patterns {
		if p.Name == "" {
			return fmt.Errorf("pattern with no name")
		}
		switch p.ResultKind {
		case "", "int", "float", "void":
		default:
			return fmt.Errorf("%s: unknown resultKind %q (want int, float, or void)", p.Name, p.ResultKind)
		}
		if p.ResultKind == "float" && p.NumFloats == 0 {
			return fmt.Errorf("%s: resultKind float needs a float argument (numFloats > 0)", p.Name)
		}
		if p.MinInts < 0 || p.MaxInts < p.MinInts {
			return fmt.Errorf("%s: invalid integer range [%d, %d]", p.Name, p.MinInts, p.MaxInts)
		}
		switch p.Layout {
		case "", "trailing", "interleaved":
		default:
			return fmt.Errorf("%s: unknown layout %q (want trailing or interleaved)", p.Name, p.Layout)
		}
		if p.NumFloats == 0 {
			if p.FloatBits != 0 || p.Layout == "interleaved" {
				return fmt.Errorf("%s: integer-only pattern must have floatBits 0 and no interleaved layout", p.Name)
			}
			continue
		}
		if p.FloatBits != 32 && p.FloatBits != 64 {
			return fmt.Errorf("%s: floatBits must be 32 or 64, got %d", p.Name, p.FloatBits)
		}
		if p.NumFloats > maxFloatArgs {
			return fmt.Errorf("%s: %d float arguments exceeds the maximum of %d", p.Name, p.NumFloats, maxFloatArgs)
		}
		if p.Layout == "interleaved" {
			if p.NumFloats != 1 {
				return fmt.Errorf("%s: interleaved layout supports exactly 1 float, got %d", p.Name, p.NumFloats)
			}
			if p.MinInts < 1 {
				return fmt.Errorf("%s: interleaved layout needs at least 1 integer (minInts >= 1)", p.Name)
			}
		}
		if total := p.MaxInts + p.NumFloats; total > maxTotalArgs {
			return fmt.Errorf("%s: %d total arguments exceeds ffi.MaxArgs (%d)", p.Name, total, maxTotalArgs)
		}
	}
	return nil
}

// arg is one wrapper parameter: an integer word or a float of a given width.
type arg struct {
	Name  string // "a1", "f1"
	Type  string // "uintptr", "float32", "float64"
	Float bool
	Pos   int // positional index in the ffi.Call args array
}

// wrapper is one fully-resolved function to emit.
type wrapper struct {
	Name     string // "Call2Float32x1"
	Doc      string // one-line summary
	Params   []arg  // in declared (call) order
	N        int    // total argument count (Params less fn)
	Mask     uint32 // float-position bitmask for ffi.Call
	Result   string // "uintptr", "float32", "float64", or "" for void
	FloatRet bool
}

type output struct {
	Package      string
	FFIImport    string
	Target       string // "ffi" or "purego"
	PuregoImport string // import path when Target is "purego"
	NeedMath     bool
	Wrappers     []wrapper
}

func (o output) HasImports() bool {
	if o.Target == "purego" {
		return o.NeedMath || o.PuregoImport != ""
	}
	return o.NeedMath || o.FFIImport != ""
}

// PuregoQual is the package qualifier for purego calls: "purego." when the wrappers
// import purego, or "" when they live in the purego package itself.
func (o output) PuregoQual() string {
	if o.PuregoImport == "" {
		return ""
	}
	return "purego."
}

func needMath(wrappers []wrapper) bool {
	for _, w := range wrappers {
		if w.FloatRet {
			return true
		}
		for _, p := range w.Params {
			if p.Float {
				return true
			}
		}
	}
	return false
}

// expand turns the config into the flat, ordered list of wrappers to emit.
func expand(cfg config) []wrapper {
	var out []wrapper
	for _, p := range cfg.Patterns {
		for ni := p.MinInts; ni <= p.MaxInts; ni++ {
			out = append(out, build(p, ni))
		}
	}
	return out
}

// build resolves one wrapper: pattern p with ni integer arguments.
func build(p pattern, ni int) wrapper {
	ftype := "float32"
	if p.FloatBits == 64 {
		ftype = "float64"
	}

	var params []arg
	var mask uint32
	switch p.Layout {
	case "", "trailing":
		// Integer words first, then the float arguments.
		for i := range ni {
			params = append(params, arg{Name: fmt.Sprintf("a%d", i+1), Type: "uintptr", Pos: len(params)})
		}
		for i := range p.NumFloats {
			pos := len(params)
			mask |= 1 << uint(pos)
			params = append(params, arg{Name: fmt.Sprintf("f%d", i+1), Type: ftype, Float: true, Pos: pos})
		}
	case "interleaved":
		// One float positioned after the first integer, then the rest of the ints.
		// (NumFloats is 1 for the interleaved patterns.)
		params = append(params, arg{Name: "a1", Type: "uintptr", Pos: 0})
		pos := len(params)
		mask |= 1 << uint(pos)
		params = append(params, arg{Name: "f1", Type: ftype, Float: true, Pos: pos})
		for i := 1; i < ni; i++ {
			params = append(params, arg{Name: fmt.Sprintf("a%d", i+1), Type: "uintptr", Pos: len(params)})
		}
	}

	w := wrapper{
		Name:   "Call" + wrapperSuffix(p, ni),
		Params: params,
		N:      len(params),
		Mask:   mask,
	}
	switch resultKind(p) {
	case "float":
		w.Result = ftype
		w.FloatRet = true
	case "int":
		w.Result = "uintptr"
	case "void":
		w.Result = ""
	}
	w.Doc = docLine(w, p, ni)
	return w
}

// resultKind returns the wrapper result type for a pattern: the explicit
// ResultKind if set, else the back-compatible default — "float" for a
// float-bearing pattern, "int" otherwise. A float-argument pattern with
// resultKind "int" encodes the float bits into the argument words but reads an
// integer (handle) result from r1, the shape mlx-style array constructors need
// (float scalar in, array-handle out).
func resultKind(p pattern) string {
	if p.ResultKind != "" {
		return p.ResultKind
	}
	if p.NumFloats > 0 {
		return "float"
	}
	return "int"
}

// checkMasks verifies, for every wrapper, that its float-position mask names
// exactly the float parameters and nothing else. A wrong mask is silent at
// compile time — an unset bit lands a float in an integer register (a few-ULP
// result corruption), an extra bit reads an integer word as a float — so this
// re-derives the expected mask independently from the resolved parameter list
// rather than trusting the bit-shifting in build, and fails generation on any
// mismatch. It is the generator's own guard on the invariant every emitted
// Call<N>Float<W>xM wrapper depends on.
func checkMasks(ws []wrapper) error {
	for _, w := range ws {
		var want uint32
		for _, a := range w.Params {
			if !a.Float {
				continue
			}
			if a.Pos < 0 || a.Pos >= maxTotalArgs {
				return fmt.Errorf("%s: float argument %q at position %d is out of range [0, %d)", w.Name, a.Name, a.Pos, maxTotalArgs)
			}
			want |= 1 << uint(a.Pos)
		}
		if want != w.Mask {
			return fmt.Errorf("%s: float mask %#b does not match the float arguments (want %#b)", w.Name, w.Mask, want)
		}
	}
	return nil
}

// checkPuregoShapes rejects wrapper shapes stock purego's syscall entry points
// cannot express, so -target purego fails at generation rather than emitting a call
// to a nonexistent function. Purego offers SyscallN for the integer-only shape and
// Syscall<N>Float32x1 / Syscall<N>Float64x1 for a single trailing float; it has no
// interleaved-float and no multi-float entry point.
func checkPuregoShapes(ws []wrapper) error {
	for _, w := range ws {
		if w.FloatRet {
			return fmt.Errorf("%s: -target purego cannot return a float; the purego "+
				"Syscall<N>Float<W>x1 family returns the integer result register only "+
				"(use resultKind int for a float-argument, handle-result wrapper)", w.Name)
		}
		floats := 0
		trailing := true
		for i, a := range w.Params {
			if a.Float {
				floats++
				if i != len(w.Params)-1 {
					trailing = false
				}
			}
		}
		switch {
		case floats == 0:
			// SyscallN handles the integer-only shape.
		case floats == 1 && trailing:
			// Syscall<N>Float32x1 / Syscall<N>Float64x1 handle one trailing float.
		default:
			return fmt.Errorf("%s: -target purego cannot express this shape "+
				"(purego has SyscallN and Syscall<N>Float32x1/Float64x1 only: "+
				"integer-only or exactly one trailing float; got %d floats%s)",
				w.Name, floats, map[bool]string{false: ", not all trailing", true: ""}[trailing])
		}
		if w.N > 15 && floats == 1 {
			return fmt.Errorf("%s: -target purego supports at most 15 integer words before a trailing float", w.Name)
		}
	}
	return nil
}

// wrapperSuffix builds the name suffix after "Call": the integer count, then the
// float shape for float-bearing patterns.
func wrapperSuffix(p pattern, ni int) string {
	suffix := fmt.Sprintf("%d", ni)
	if p.NumFloats == 0 {
		return suffix
	}
	layout := ""
	if p.Layout == "interleaved" {
		layout = "Interleaved"
	}
	return suffix + fmt.Sprintf("%sFloat%dx%d", layout, p.FloatBits, p.NumFloats)
}

func docLine(w wrapper, p pattern, ni int) string {
	ints := fmt.Sprintf("%d integer argument word(s)", ni)
	ctype := "float"
	if p.FloatBits == 64 {
		ctype = "double"
	}
	// result describes the return: void, an integer/handle, or a native float
	// (named by its C type — float or double — to match the argument wording).
	result := "returns the integer result"
	switch {
	case w.Result == "":
		result = "discards the result"
	case w.FloatRet:
		result = fmt.Sprintf("returns the %s result", ctype)
	}
	if p.NumFloats == 0 {
		return fmt.Sprintf("%s calls fn with %s and %s.", w.Name, ints, result)
	}
	where := "trailing"
	if p.Layout == "interleaved" {
		where = "interleaved"
	}
	return fmt.Sprintf("%s calls fn with %s and %d %s C %s(s) and %s.",
		w.Name, ints, p.NumFloats, where, ctype, result)
}

var funcs = template.FuncMap{
	"encode": encode,
	"ffi": func(importPath, name string) string {
		if importPath == "" {
			return name
		}
		return "ffi." + name
	},
	"hexmask": func(m uint32) string {
		if m == 0 {
			return "0"
		}
		return fmt.Sprintf("0b%b", m)
	},
	"pgcall": pgcall,
}

// pgcall renders the stock-purego call expression for a wrapper: the SyscallN family
// for the integer-only shape, and the Syscall<N>Float32x1 / Syscall<N>Float64x1
// family for a single trailing float. qual is the package qualifier ("purego." or
// "" for the local package). checkPuregoShapes has already rejected any shape this
// cannot express, so pgcall need not re-validate.
func pgcall(qual string, w wrapper) string {
	ints := 0
	var floatArg *arg
	for i := range w.Params {
		if w.Params[i].Float {
			floatArg = &w.Params[i]
		} else {
			ints++
		}
	}
	args := "fn"
	for _, p := range w.Params {
		if !p.Float {
			args += ", " + p.Name
		}
	}
	if floatArg == nil {
		return fmt.Sprintf("%sSyscallN(%s)", qual, args)
	}
	width := 32
	if floatArg.Type == "float64" {
		width = 64
	}
	return fmt.Sprintf("%sSyscall%dFloat%dx1(%s, %s)", qual, ints, width, args, floatArg.Name)
}

// encode is the argument-assignment line for one parameter: a float is stored as
// its IEEE-754 bits, an integer word verbatim.
func encode(a arg) string {
	if a.Float {
		if a.Type == "float32" {
			return fmt.Sprintf("args[%d] = uintptr(math.Float32bits(%s))", a.Pos, a.Name)
		}
		return fmt.Sprintf("args[%d] = uintptr(math.Float64bits(%s))", a.Pos, a.Name)
	}
	return fmt.Sprintf("args[%d] = %s", a.Pos, a.Name)
}

var tmpl = template.Must(template.New("calls").Funcs(funcs).Parse(`// Code generated by ffi-callgen; DO NOT EDIT.

// Package calls provides exported, well-typed wrappers over github.com/tmc/ffi's
// Call and CallFloat, one per fixed C argument shape.
//
// Each wrapper takes the C function pointer (from ffi.Sym) followed by real Go
// argument types, so callers never build a [ffi.MaxArgs] array or a float-position
// mask by hand. Names read Call<ints>[<Layout>Float<bits>x<count>]: Call2 is two
// integer words returning an integer; Call2Float32x1 is two ints then one trailing
// C float (float32) returning a float; Call1InterleavedFloat64x1 places one C
// double between integer words. Integer words are uintptr — convert any integer or
// pointer argument to uintptr at the call site. A wrapper adds no allocation of its
// own, and the call path is allocation-free in the steady state (ffi pools its
// dispatch argument block).
//
// Each integer word is passed as a full 8 bytes. On darwin/arm64 a C argument
// narrower than that (int32, int16, int8, bool) past the eighth integer register
// is packed at its natural size on the stack, which these wrappers cannot express;
// call such a function through ffi.CallWidths instead.
//
// Each wrapper is marked //go:uintptrescapes, so a Go pointer converted to uintptr in
// a call argument is kept alive and unmoved for the duration of the call. Callers
// therefore do not need a separate runtime.KeepAlive for pointers passed directly as
// wrapper arguments. (The lower-level ffi.Call/ffi.CallFloat do not pin; callers
// laundering pointers through those, or storing them off the argument list, still
// follow the ffi.Call contract and are checked by cmd/ffivet.)
//
// This file is generated by cmd/ffi-callgen; edit the pattern config there and
// re-run go generate, do not edit here.
package {{.Package}}

{{- if .HasImports}}
import (
{{- if .NeedMath}}
	"math"
{{- end}}
{{- if .FFIImport}}
	"github.com/tmc/ffi"
{{- end}}
)
{{end}}
{{range .Wrappers}}
// {{.Doc}}
//
//go:uintptrescapes
func {{.Name}}(fn uintptr{{range .Params}}, {{.Name}} {{.Type}}{{end}}){{if .Result}} {{.Result}}{{end}} {
	var args [{{ffi $.FFIImport "MaxArgs"}}]uintptr
{{- range .Params}}
	{{encode .}}
{{- end}}
{{- if .FloatRet}}
	_, rf1 := {{ffi $.FFIImport "CallFloat"}}(fn, {{.N}}, &args, {{hexmask .Mask}})
{{- if eq .Result "float32"}}
	return math.Float32frombits(uint32(rf1))
{{- else}}
	return math.Float64frombits(uint64(rf1))
{{- end}}
{{- else if .Result}}
	r1, _, _ := {{ffi $.FFIImport "Call"}}(fn, {{.N}}, &args, {{hexmask .Mask}})
	return {{.Result}}(r1)
{{- else}}
	{{ffi $.FFIImport "Call"}}(fn, {{.N}}, &args, {{hexmask .Mask}})
{{- end}}
}
{{end}}`))

// puregoTmpl emits wrappers over stock purego's syscall entry points directly, with
// no ffi dependency. Each wrapper calls purego.SyscallN or a
// Syscall<N>Float<W>x1 variant and returns the integer result register; float
// arguments are passed as real floats and packed by purego. checkPuregoShapes has
// already rejected shapes purego cannot express (interleaved or multi-float,
// float-returning).
var puregoTmpl = template.Must(template.New("purego").Funcs(funcs).Parse(`// Code generated by ffi-callgen; DO NOT EDIT.

// Package {{.Package}} provides exported, well-typed wrappers over stock
// github.com/ebitengine/purego's syscall entry points, one per fixed C argument
// shape. Unlike the ffi-funnel target, these call purego.SyscallN and the
// purego.Syscall<N>Float<W>x1 family directly, so the package depends only on
// unmodified upstream purego and is go-gettable without github.com/tmc/ffi.
//
// Names read Call<ints>[Float<bits>x1]: Call2 is two integer words; Call2Float32x1
// is two ints then one trailing C float. Integer words are uintptr — convert any
// integer or pointer argument to uintptr at the call site. Each wrapper returns the
// integer result register (uintptr); a float-argument wrapper returns the C
// function's integer/handle result, not a float.
//
// Each integer word is passed as a full 8 bytes. On darwin/arm64 a C argument
// narrower than that (int32, int16, int8, bool) past the eighth integer register
// is packed at its natural size on the stack, which these wrappers cannot express.
//
// Each wrapper is marked //go:uintptrescapes, so a Go pointer converted to uintptr
// in a call argument is kept alive and unmoved for the call. Note purego.SyscallN is
// variadic, so the integer-only wrappers allocate a slice for the argument list; the
// trailing-float variants are fixed-arity and do not.
//
// These wrappers, and the purego SyscallN / Syscall<N>Float<W>x1 entry points they
// call, all carry //go:uintptrescapes and so pin their own pointer arguments. Lint
// call sites with cmd/ffivet using -target-pins (for example: ffivet -pkg <this
// package> -funcs Call0,Call1,... -target-pins).
//
// The integer-only wrappers call purego.SyscallN, which is available in released
// purego. The trailing-float wrappers call the purego.Syscall<N>Float32x1 /
// Syscall<N>Float64x1 family, which requires a purego version that exports those
// entry points; generate only integer patterns to target released purego.
//
// This file is generated by cmd/ffi-callgen; edit the pattern config there and
// re-run go generate, do not edit here.
package {{.Package}}

{{- if .HasImports}}
import (
{{- if .PuregoImport}}
	"{{.PuregoImport}}"
{{- end}}
)
{{end}}
{{range .Wrappers}}
// {{.Doc}}
//
//go:uintptrescapes
func {{.Name}}(fn uintptr{{range .Params}}, {{.Name}} {{.Type}}{{end}}){{if .Result}} {{.Result}}{{end}} {
{{- if .Result}}
	r1, _, _ := {{pgcall $.PuregoQual .}}
	return {{.Result}}(r1)
{{- else}}
	{{pgcall $.PuregoQual .}}
{{- end}}
}
{{end}}`))
