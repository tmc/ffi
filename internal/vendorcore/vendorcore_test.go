// SPDX-License-Identifier: Apache-2.0

package vendorcore

import (
	"strings"
	"testing"
)

// TestSliceTrampoline checks that the syscallX body is kept and everything from
// TEXT callbackasm onward (plus the SPDX preamble) is dropped.
func TestSliceTrampoline(t *testing.T) {
	const in = `// SPDX-License-Identifier: Apache-2.0
// SPDX-FileCopyrightText: 2022 The Ebitengine Authors

//go:build darwin || linux

#include "textflag.h"

GLOBL ·syscallXABI0(SB), NOPTR|RODATA, $8
DATA ·syscallXABI0(SB)/8, $syscallX(SB)
TEXT syscallX(SB), NOSPLIT, $0
	MOVD syscallArgs_a1(R0), R1
	RET

TEXT callbackasm1(SB), NOSPLIT|NOFRAME, $0
	MOVD $0, R0
	RET
`
	got, err := SliceTrampoline(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "SPDX") {
		t.Error("SPDX preamble should be dropped")
	}
	if strings.Contains(got, "callbackasm") {
		t.Error("callbackasm trampoline should be dropped")
	}
	for _, want := range []string{
		"//go:build darwin || linux",
		"DATA ·syscallXABI0(SB)/8, $syscallX(SB)",
		"TEXT syscallX(SB), NOSPLIT, $0",
		"MOVD syscallArgs_a1(R0), R1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("sliced output missing %q\n---\n%s", want, got)
		}
	}
	if strings.HasSuffix(got, "\n\n") {
		t.Error("trailing blank lines not trimmed")
	}
}

// TestSliceTrampolineNoSyscallX errors when the file has no syscallX (guards
// against silently emitting an empty trampoline after an upstream rename).
func TestSliceTrampolineNoSyscallX(t *testing.T) {
	_, err := SliceTrampoline("//go:build linux\nTEXT other(SB), NOSPLIT, $0\n\tRET\n")
	if err == nil {
		t.Fatal("expected error when TEXT syscallX is absent")
	}
}

// TestSliceTrampolineArm64NoCallback handles the arm64 shape, where syscallX is
// the whole file (no callbackasm follows).
func TestSliceTrampolineArm64NoCallback(t *testing.T) {
	const in = `//go:build arm64
TEXT syscallX(SB), NOSPLIT, $0
	MOVD syscallArgs_fn(R0), R1
	RET
`
	got, err := SliceTrampoline(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "syscallArgs_fn") || !strings.HasSuffix(got, "RET\n") {
		t.Errorf("arm64 trampoline body not preserved:\n%s", got)
	}
}

func TestStripSPDX(t *testing.T) {
	got := StripSPDX("// SPDX foo\n// SPDX bar\n\n//go:build darwin\n#include \"x.h\"\n")
	if strings.Contains(got, "SPDX") || !strings.HasPrefix(got, "//go:build darwin") {
		t.Errorf("StripSPDX wrong: %q", got)
	}
}

func TestReplaceWholeWord(t *testing.T) {
	cases := []struct{ in, old, new, want string }{
		// syscallX renames, but syscallXABI0 (contains it) does not.
		{"$syscallX(SB)", "syscallX", "ffi_syscallX", "$ffi_syscallX(SB)"},
		{"·syscallXABI0(SB)", "syscallX", "ffi_syscallX", "·syscallXABI0(SB)"},
		{"TEXT dlopen(SB)", "dlopen", "ffi_dlopen", "TEXT ffi_dlopen(SB)"},
		// a longer word containing the target is untouched.
		{"mydlopen2", "dlopen", "ffi_dlopen", "mydlopen2"},
		// multiple occurrences.
		{"syscallX $syscallX", "syscallX", "P_syscallX", "P_syscallX $P_syscallX"},
	}
	for _, c := range cases {
		if got := ReplaceWholeWord(c.in, c.old, c.new); got != c.want {
			t.Errorf("ReplaceWholeWord(%q,%q,%q) = %q, want %q", c.in, c.old, c.new, got, c.want)
		}
	}
}

// TestApplyPrefix checks the two rename rules together: global symbols get the
// prefix, but the second field of cgo_import_dynamic (the real C symbol) does not.
func TestApplyPrefix(t *testing.T) {
	in := "TEXT syscallX(SB), NOSPLIT, $0\n" +
		"DATA ·syscallXABI0(SB)/8, $syscallX(SB)\n" +
		"TEXT dlopen(SB)\n\tJMP purego_dlopen(SB)\n" +
		"//go:cgo_import_dynamic purego_dlopen dlopen \"/usr/lib/libSystem.B.dylib\"\n" +
		"//go:cgo_import_dynamic purego_error __error \"/usr/lib/libSystem.B.dylib\"\n"
	got := ApplyPrefix("ffi_", in)
	for _, want := range []string{
		"TEXT ffi_syscallX(SB)",
		"$ffi_syscallX(SB)",
		"·syscallXABI0(SB)", // package-local, untouched
		"TEXT ffi_dlopen(SB)",
		"JMP ffi_purego_dlopen(SB)",
		"//go:cgo_import_dynamic ffi_purego_dlopen dlopen ", // alias prefixed, C name kept
		"//go:cgo_import_dynamic ffi_purego_error __error ", // __error kept verbatim
	} {
		if !strings.Contains(got, want) {
			t.Errorf("ApplyPrefix missing %q\n---\n%s", want, got)
		}
	}
	// The real C symbol must NOT have been prefixed anywhere.
	if strings.Contains(got, "ffi_dlopen \"") || strings.Contains(got, "ffi___error") {
		t.Errorf("real C symbol was wrongly prefixed:\n%s", got)
	}
	// Empty prefix is a no-op.
	if ApplyPrefix("", in) != in {
		t.Error("empty prefix should be a no-op")
	}
}
