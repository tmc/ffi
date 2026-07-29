// SPDX-License-Identifier: Apache-2.0

// Package vendorcore holds the source-rewriting primitives shared by the vendor
// and eject tools: whole-word global-symbol prefixing (so a vendored or ejected
// copy can coexist in one binary with a real purego or another fork), the
// //go:cgo_import_dynamic special case, the SPDX-preamble stripper, and the
// syscallX trampoline slicer.
//
// These are pure text transforms with no ffi/purego imports, so the same rewriting
// serves both directions identically. Only one of them ships here: cmd/ffi-eject
// (ffi bridge -> a consumer's internal/ffi). The other direction, vendoring the
// purego trampoline INTO ffi, has not landed on main — it lives on the
// spike/vendor-purego branch as cmd/ffi-vendor.
package vendorcore

import (
	"fmt"
	"strings"
)

// GlobalSyms are the assembly-level symbols the vendored trampoline and loader
// export into the GLOBAL (non-package-scoped) link namespace. A fork that must
// coexist in one binary with a real purego — or with another vendored fork —
// renames each with the fork's prefix, because two definitions of the same
// global symbol are a link-time "duplicated definition" error. Package-scoped
// symbols (·syscallXABI0, the syscallArgs_* go_asm.h offsets) and pulled runtime
// symbols (runtime.cgocall) are unaffected and never renamed.
//
// The cgo_import_dynamic names (purego_dlopen, purego_error, ...) do not strictly
// collide — duplicate dynamic imports dedupe — but they are renamed too, so a
// fork's object files name nothing "purego".
var GlobalSyms = []string{
	"syscallX",
	"dlopen", "dlsym", "dlerror", "dlclose",
	"purego_dlopen", "purego_dlsym", "purego_dlerror", "purego_dlclose", "purego_error",
}

// ApplyPrefix renames every symbol in GlobalSyms in asm or Go source to
// prefix+sym, as a whole-word substitution so e.g. "syscallX" is renamed but
// "syscallXABI0" (a distinct, package-local symbol) is left untouched. An empty
// prefix is a no-op.
//
// One case must NOT be blanket-renamed: the second field of a
// //go:cgo_import_dynamic directive is the real C symbol in the shared library
// (dlopen, __error, ...). Renaming it would make dyld search libSystem for a
// symbol that does not exist. Only the first field (the local alias) is prefixed.
// ApplyPrefix handles those lines specially before the general substitution.
func ApplyPrefix(prefix, s string) string {
	if prefix == "" {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "//go:cgo_import_dynamic") {
			lines[i] = prefixDynamicImport(prefix, ln)
		} else {
			for _, sym := range GlobalSyms {
				lines[i] = ReplaceWholeWord(lines[i], sym, prefix+sym)
			}
		}
	}
	return strings.Join(lines, "\n")
}

// prefixDynamicImport prefixes only the local-alias field of a
// //go:cgo_import_dynamic <localname> <cname> "<lib>" directive, leaving the real
// C symbol name and library path untouched.
func prefixDynamicImport(prefix, line string) string {
	fields := strings.Fields(line)
	// fields[0] = "//go:cgo_import_dynamic", fields[1] = local alias to prefix.
	if len(fields) >= 2 {
		fields[1] = prefix + fields[1]
	}
	return strings.Join(fields, " ")
}

// ReplaceWholeWord replaces old with new only where old is bounded by non-symbol
// characters on both sides (a symbol char is a letter, digit, or underscore), so
// a rename does not corrupt a longer identifier that contains old as a substring.
func ReplaceWholeWord(s, old, new string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, old)
		if i < 0 {
			b.WriteString(s)
			break
		}
		before := i == 0 || !isSymChar(s[i-1])
		after := i+len(old) >= len(s) || !isSymChar(s[i+len(old)])
		b.WriteString(s[:i])
		if before && after {
			b.WriteString(new)
		} else {
			b.WriteString(old)
		}
		s = s[i+len(old):]
	}
	return b.String()
}

func isSymChar(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// SliceTrampoline keeps everything from the file's //go:build line through the
// end of the TEXT syscallX body, dropping the SPDX preamble (the caller supplies
// its own provenance header) and everything from TEXT callbackasm onward. It
// errors if TEXT syscallX is absent, so an upstream rename fails loudly rather
// than emitting an empty trampoline.
func SliceTrampoline(s string) (string, error) {
	lines := strings.Split(s, "\n")

	// Find the build-tag line to start from (skip the SPDX preamble; the caller
	// adds its own provenance header instead).
	start := 0
	for i, ln := range lines {
		if strings.HasPrefix(ln, "//go:build") {
			start = i
			break
		}
	}
	// Find TEXT callbackasm (if any) — the trampoline ends just before it.
	end := len(lines)
	sawSyscallX := false
	for i := start; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "TEXT syscallX(SB)") {
			sawSyscallX = true
		}
		if strings.HasPrefix(lines[i], "TEXT callbackasm") {
			end = i
			break
		}
	}
	if !sawSyscallX {
		return "", fmt.Errorf("TEXT syscallX not found")
	}
	// Trim trailing blank lines before callbackasm.
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return strings.Join(lines[start:end], "\n") + "\n", nil
}

// StripSPDX drops a leading SPDX comment block, returning the source from its
// //go:build line onward. If there is no build tag it returns s unchanged.
func StripSPDX(s string) string {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		if strings.HasPrefix(ln, "//go:build") {
			return strings.Join(lines[i:], "\n")
		}
	}
	return s
}
