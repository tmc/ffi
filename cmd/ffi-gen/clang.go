package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// This file is the C-header front-end. It runs clang's JSON AST dumper over a
// header, walks its FunctionDecl nodes, and lowers each C signature to the same
// spec value the spec-file parser produces — so all downstream validation and
// emission is shared. The type lowering is deliberately coarse: ffi-gen only
// needs to know whether each argument travels in an integer or floating-point
// register slot, so every scalar collapses to one of the Go type names classify
// already understands, and every pointer collapses to uintptr.

// skip records a header function that ffi-gen could not express, with the reason.
// A header declares many functions; refusing the whole run because one signature
// is unsupported is wrong, but dropping it silently would hide missing coverage,
// so each drop is reported to the caller.
type skip struct {
	name   string
	reason string
}

// parseHeader parses a C header via clang and returns a spec for every function
// it can express. Functions it cannot express (an unsupported type, a struct
// passed by value, a variadic signature, more floating-point arguments than a
// register file holds) are returned in skips rather than aborting the run. If only
// is non-empty, only the named functions are considered.
func parseHeader(filename string, clangArgs, only []string) ([]spec, []skip, error) {
	root, err := runClangAST(filename, clangArgs)
	if err != nil {
		return nil, nil, err
	}
	want := make(map[string]bool, len(only))
	for _, n := range only {
		want[n] = true
	}

	src := filepath.Clean(filename)
	var specs []spec
	var skips []skip
	seen := make(map[string]bool)
	lastFile := ""
	for i := range root.Inner {
		node := &root.Inner[i]
		// clang omits the file on a node when it repeats the previous node's file,
		// so carry the last seen location forward.
		if node.Loc.File != "" {
			lastFile = node.Loc.File
		}
		if node.Kind != "FunctionDecl" || node.Name == "" {
			continue
		}
		// Only functions declared in the target header itself, not ones pulled in
		// from system headers it includes.
		if filepath.Clean(lastFile) != src {
			continue
		}
		if len(want) > 0 && !want[node.Name] {
			continue
		}
		if seen[node.Name] {
			continue
		}
		seen[node.Name] = true

		s, err := specFromFunc(node)
		if err != nil {
			skips = append(skips, skip{name: node.Name, reason: err.Error()})
			continue
		}
		specs = append(specs, s)
	}

	// A requested symbol that never appeared is a hard error: the caller named a
	// function this header does not declare, which is almost always a typo.
	for _, n := range only {
		if !seen[n] {
			return nil, nil, fmt.Errorf("function %q not found in %s", n, filename)
		}
	}
	return specs, skips, nil
}

// specFromFunc lowers one clang FunctionDecl to a spec, applying the same
// fail-closed shape check the spec-file path uses.
func specFromFunc(node *clangNode) (spec, error) {
	// A variadic C function has no fixed arity to generate a wrapper for. Lowering
	// one to its declared parameters would emit a plausible-looking binding that
	// silently drops every variadic argument, and on the System V amd64 ABI a
	// floating-point variadic argument is not callable through ffi at all: the ABI
	// requires AL to hold the number of vector registers used, and the trampoline
	// hardcodes it to zero. Call such a function through ffi.Call directly, where
	// the argument count is the caller's to choose.
	if node.Variadic {
		return spec{}, fmt.Errorf("variadic function (build the call with ffi.Call; a wrapper has no fixed arity)")
	}

	result, err := goType(parseFuncReturnType(node.Type.QualType))
	if err != nil {
		return spec{}, fmt.Errorf("result: %w", err)
	}
	if result == "void" {
		result = ""
	}

	var params []param
	for i := range node.Inner {
		child := &node.Inner[i]
		if child.Kind != "ParmVarDecl" {
			continue
		}
		typ, err := goType(child.Type.QualType)
		if err != nil {
			return spec{}, err
		}
		name := child.Name
		if name == "" {
			name = fmt.Sprintf("a%d", len(params)+1)
		}
		params = append(params, param{name: name, typ: typ})
	}
	if err := validateShape(params); err != nil {
		return spec{}, err
	}
	return spec{name: exportName(node.Name), params: params, result: result}, nil
}

// exportName makes a C function name an exported Go identifier: underscore-
// separated words become capitalized words (my_powf -> MyPowf, SDL_Init ->
// SDLInit), since exported Go names carry no underscores. C names are
// conventionally lower-case, which would generate an unexported
// (uncallable-from-outside) wrapper.
func exportName(c string) string {
	var b strings.Builder
	for word := range strings.SplitSeq(c, "_") {
		if word == "" {
			continue
		}
		r := []rune(word)
		if r[0] >= 'a' && r[0] <= 'z' {
			r[0] -= 'a' - 'A'
		}
		b.WriteString(string(r))
	}
	return b.String()
}

// goType maps a clang qualified C type to the Go type name classify understands.
// Pointers (and arrays, which decay to pointers as C arguments) become uintptr;
// scalars map by name. A struct or union passed by value is rejected: ffi passes
// aggregates only by pointer.
func goType(qt string) (string, error) {
	t := strings.TrimSpace(qt)
	// Drop const/volatile qualifiers; they do not affect the register slot.
	t = strings.ReplaceAll(t, "const ", "")
	t = strings.ReplaceAll(t, "volatile ", "")
	t = strings.TrimSpace(t)

	if t == "void" {
		return "void", nil
	}
	// Any pointer or array argument is a machine word in an integer slot.
	if strings.HasSuffix(t, "*") || strings.HasSuffix(t, "]") || strings.Contains(t, "(*") {
		return "uintptr", nil
	}
	if g, ok := cScalarToGo[t]; ok {
		return g, nil
	}
	if strings.HasPrefix(t, "struct ") || strings.HasPrefix(t, "union ") {
		return "", fmt.Errorf("type %q is passed by value (pass aggregates by pointer)", qt)
	}
	return "", fmt.Errorf("unsupported C type %q", qt)
}

// cScalarToGo maps C scalar spellings to the Go type name classify accepts. Each
// value is one of classify's known names, so slot classification stays in one
// place. Signed/unsigned integers of a given width share a slot, so the exact Go
// signedness here only affects the wrapper's parameter type, not the ABI.
//
// The long and unsigned long mappings assume an LP64 data model (long is 64-bit),
// which holds on the Linux, macOS, and other 64-bit Unix targets ffi supports. It
// is wrong for LLP64 (Windows, where long is 32-bit) and for any 32-bit target; a
// port to those must widen long by target, not by this table.
var cScalarToGo = map[string]string{
	"float":  "float32",
	"double": "float64",

	"char":               "int8",
	"signed char":        "int8",
	"unsigned char":      "uint8",
	"short":              "int16",
	"unsigned short":     "uint16",
	"int":                "int32",
	"unsigned int":       "uint32",
	"unsigned":           "uint32",
	"long":               "int64",  // LP64 only; see the doc comment above
	"unsigned long":      "uint64", // LP64 only; see the doc comment above
	"long long":          "int64",
	"unsigned long long": "uint64",
	"size_t":             "uintptr",
	"ssize_t":            "int64",
	"intptr_t":           "uintptr",
	"uintptr_t":          "uintptr",
	"ptrdiff_t":          "int64",

	"int8_t":   "int8",
	"int16_t":  "int16",
	"int32_t":  "int32",
	"int64_t":  "int64",
	"uint8_t":  "uint8",
	"uint16_t": "uint16",
	"uint32_t": "uint32",
	"uint64_t": "uint64",

	"_Bool": "uint8", // classify has no bool slot; a bool is a one-byte int argument
}

// clangNode is the subset of clang's JSON AST that the header front-end reads.
type clangNode struct {
	Kind string    `json:"kind"`
	Name string    `json:"name"`
	Loc  clangLoc  `json:"loc"`
	Type clangType `json:"type"`
	// Variadic is set by clang on a FunctionDecl declared with a trailing "...".
	// It is absent, not false, on a fixed-arity function.
	Variadic bool        `json:"variadic"`
	Inner    []clangNode `json:"inner"`
}

type clangLoc struct {
	File string `json:"file"`
}

type clangType struct {
	QualType string `json:"qualType"`
}

// parseFuncReturnType extracts the return type from a clang function qualType of
// the form "ReturnType (ParamType, ...)".
func parseFuncReturnType(qt string) string {
	if i := strings.LastIndex(qt, "("); i > 0 {
		return strings.TrimSpace(qt[:i])
	}
	return qt
}

// runClangAST dumps the JSON AST for filename. extraArgs typically carry include
// paths (e.g. "-I", "/usr/include").
func runClangAST(filename string, extraArgs []string) (*clangNode, error) {
	args := []string{"-Xclang", "-ast-dump=json", "-fsyntax-only", "-x", "c"}
	args = append(args, extraArgs...)
	args = append(args, filename)
	cmd := exec.Command("clang", args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("clang ast-dump: %w", err)
	}
	var root clangNode
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, fmt.Errorf("parse clang json: %w", err)
	}
	return &root, nil
}
