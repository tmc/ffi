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
// callbackasm and callbackasm1 are ejected only with -with-callbacks, but they
// belong on this list unconditionally: it is a list of names that ARE global when
// present, and a copy that does not contain them is unaffected by a rename that
// matches nothing. Both are safe to rename because nothing outside the ejected
// package resolves them — the dispatch table branches to callbackasm1 by name,
// callbackasm1 computes the table base from callbackasm, and the Go half reaches
// callbackasm through a //go:linkname this same pass rewrites. That is what
// separates them from crosscall2 below.
var GlobalSyms = []string{
	"syscallX",
	"callbackasm", "callbackasm1",
	"dlopen", "dlsym", "dlerror", "dlclose",
	"purego_dlopen", "purego_dlsym", "purego_dlerror", "purego_dlclose", "purego_error",
}

// NeverPrefixed are symbols on the vendored path that the ejected package does not
// own, so a prefix would not relocate them but disconnect them.
//
// crosscall2 is the whole list. The callback trampoline ends by calling it to
// re-enter Go, and it is supplied from outside: by runtime/cgo under
// CGO_ENABLED=1, and by fakecgo (which hands it to the runtime through
// runtime.set_crosscall2) under CGO_ENABLED=0. Both provide it under that exact
// name. The exemption is checked here rather than relied on as an absence from
// GlobalSyms, because the absence is invisible — a future edit that adds
// crosscall2 to the rename list would look reasonable and break both cgo modes.
var NeverPrefixed = map[string]bool{
	"crosscall2": true,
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
				if NeverPrefixed[sym] {
					continue
				}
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
func SliceTrampoline(s string) (string, error) { return sliceTrampoline(s, true) }

// SliceTrampolineWithCallbacks is SliceTrampoline without the callbackasm cut: it
// keeps the file from its //go:build line to the end, so the callback trampoline
// travels with the syscallX one. It is what -with-callbacks needs on amd64, where
// callbackasm1 lives in the same file the cut was made to exclude.
//
// It still requires TEXT syscallX, so an upstream rename fails the same way in
// both modes rather than only in the one that happens to be exercised.
func SliceTrampolineWithCallbacks(s string) (string, error) { return sliceTrampoline(s, false) }

func sliceTrampoline(s string, cutAtCallbackasm bool) (string, error) {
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
		if cutAtCallbackasm && strings.HasPrefix(lines[i], "TEXT callbackasm") {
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

// toolchainHeaders are the assembly headers the Go toolchain supplies on the
// assembler's own include path: the files in $GOROOT/pkg/include, plus the two it
// synthesizes per package (go_asm.h, from the package's Go declarations) and for
// the runtime (go_tls.h). An #include of any of these resolves wherever the source
// is assembled, so a vendored copy must leave them alone.
//
// Every other #include names a header that lived beside the upstream source and
// travels with it or the copy does not assemble. purego's sys_amd64.s includes
// abi_amd64.h that way; sys_arm64.s includes nothing local, which is why an
// arm64-only gate cannot catch a missing header.
var toolchainHeaders = map[string]bool{
	"asm_amd64.h":   true,
	"asm_ppc64x.h":  true,
	"asm_riscv64.h": true,
	"funcdata.h":    true,
	"textflag.h":    true,
	"go_asm.h":      true,
	"go_tls.h":      true,
}

// LocalIncludes returns the headers s includes that are not supplied by the
// toolchain, in order of first appearance and without duplicates. These are the
// headers a vendored copy of s must carry alongside it.
//
// An unrecognized toolchain header would be reported as local, and the caller
// then fails to find it beside the source — loudly, which is the intended
// direction: the alternative is emitting assembly that cannot be assembled.
func LocalIncludes(s string) []string {
	var out []string
	seen := make(map[string]bool)
	for ln := range strings.SplitSeq(s, "\n") {
		h, ok := includeName(ln)
		if !ok || toolchainHeaders[h] || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

// RenameIncludes rewrites every non-toolchain #include in s to the name rename
// returns for it, so a vendored header can be written under a name that marks its
// provenance instead of shadowing the upstream basename.
func RenameIncludes(s string, rename func(string) string) string {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		h, ok := includeName(ln)
		if !ok || toolchainHeaders[h] {
			continue
		}
		lines[i] = strings.Replace(ln, `"`+h+`"`, `"`+rename(h)+`"`, 1)
	}
	return strings.Join(lines, "\n")
}

// includeName returns the quoted header named by an #include line. Angle-bracket
// includes are not used by Go assembly and are not recognized.
func includeName(line string) (string, bool) {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "#include") {
		return "", false
	}
	i := strings.Index(t, `"`)
	if i < 0 {
		return "", false
	}
	j := strings.Index(t[i+1:], `"`)
	if j < 0 {
		return "", false
	}
	return t[i+1 : i+1+j], true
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
