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

// TestLocalIncludes separates the headers the toolchain supplies from the ones
// that live beside the source and must be vendored with it.
func TestLocalIncludes(t *testing.T) {
	const in = `//go:build darwin

#include "textflag.h"
#include "abi_amd64.h"
#include "go_asm.h"
#include "funcdata.h"
	#include "abi_amd64.h"
#include "helper.h"
`
	got := LocalIncludes(in)
	want := []string{"abi_amd64.h", "helper.h"}
	if len(got) != len(want) {
		t.Fatalf("LocalIncludes = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("LocalIncludes[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestRenameIncludes rewrites only the local headers, so the vendored copy points
// at the vendored names while toolchain includes keep resolving on their own path.
func TestRenameIncludes(t *testing.T) {
	const in = `#include "textflag.h"
#include "abi_amd64.h"
	PUSH_REGS_HOST_TO_ABI0()
`
	got := RenameIncludes(in, func(h string) string { return "vendor_" + h })
	if !strings.Contains(got, `#include "textflag.h"`) {
		t.Error("toolchain include should be untouched")
	}
	if !strings.Contains(got, `#include "vendor_abi_amd64.h"`) {
		t.Errorf("local include not renamed:\n%s", got)
	}
}

// TestNeverPrefixedSurvivesGlobalSyms checks the crosscall2 exemption is an
// exemption and not an accident of crosscall2 being absent from GlobalSyms.
//
// The exemption defends against one specific future edit: adding crosscall2 to
// the rename list, which reads as an obvious omission — it is a global symbol the
// vendored callback trampoline names, so it looks exactly like the others. It is
// not. runtime/cgo supplies it under CGO_ENABLED=1 and fakecgo under 0, both by
// fixed name, so renaming it disconnects the return path into Go rather than
// relocating it. The test adds it to GlobalSyms on purpose and asserts the pass
// still leaves it alone.
func TestNeverPrefixedSurvivesGlobalSyms(t *testing.T) {
	saved := GlobalSyms
	t.Cleanup(func() { GlobalSyms = saved })
	GlobalSyms = append(append([]string{}, saved...), "crosscall2")

	const in = `TEXT callbackasm1(SB), NOSPLIT|NOFRAME, $0
	BL crosscall2(SB)
`
	got := ApplyPrefix("fork_", in)
	if !strings.Contains(got, "TEXT fork_callbackasm1(SB)") {
		t.Errorf("callbackasm1 was not prefixed:\n%s", got)
	}
	if strings.Contains(got, "fork_crosscall2") {
		t.Errorf("crosscall2 was prefixed despite NeverPrefixed:\n%s", got)
	}
}
