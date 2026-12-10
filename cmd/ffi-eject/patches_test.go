package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// patchTestPuregoVersion is the purego the patches in this file are written
// against. A bump moves the context out from under them, which is the same
// failure a consumer's patch would hit — and the reason -F 0 makes it loud.
const patchTestPuregoVersion = "v0.11.3"

// markerPatch inserts a recognizable line into purego's arm64 trampoline. The
// context is the include block, which sits above the sliced region's start so the
// marker survives SliceTrampoline.
const markerPatch = `--- a/sys_arm64.s
+++ b/sys_arm64.s
@@ -6,2 +6,3 @@
 #include "textflag.h"
+// ffi-eject test patch marker
 #include "go_asm.h"
`

// newPatchModule creates a throwaway consumer module with purego downloaded, and
// returns its directory.
func newPatchModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"),
		"module example.com/patched\n\ngo 1.23\n\nrequire github.com/ebitengine/purego "+patchTestPuregoVersion+"\n")
	dl := exec.Command("go", "mod", "download", puregoPath)
	dl.Dir = dir
	if out, err := dl.CombinedOutput(); err != nil {
		t.Fatalf("go mod download: %v\n%s", err, out)
	}
	return dir
}

// writePatchDir writes a -patch directory containing the given name->content
// files and returns its path.
func writePatchDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		writeFile(t, filepath.Join(dir, name), body)
	}
	return dir
}

func patchOptions(t *testing.T, mod, patchDir string) options {
	t.Helper()
	return options{
		src:           repoRoot(t),
		mod:           mod,
		out:           filepath.Join(mod, "internal", "ffi"),
		pkg:           "ffi",
		mode:          "inline",
		prefix:        "ejp",
		patchDir:      patchDir,
		puregoVersion: patchTestPuregoVersion,
	}
}

// TestPatchApplies is the feature's happy path: a local change to purego's
// assembly harness, carried as a patch against pristine upstream rather than as
// an edited copy, lands in the vendored output and still assembles.
func TestPatchApplies(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects and assembles a module")
	}
	mod := newPatchModule(t)
	patchDir := writePatchDir(t, map[string]string{"sys_arm64.s.patch": markerPatch})

	o := patchOptions(t, mod, patchDir)
	if err := run(o); err != nil {
		t.Fatalf("eject: %v", err)
	}

	got := readFile(t, filepath.Join(o.out, "vendor_sys_arm64.s"))
	if !strings.Contains(got, "// ffi-eject test patch marker") {
		t.Errorf("patch did not reach the vendored trampoline:\n%s", got)
	}
	// The ejected copy must say on its face that it is not stock purego.
	if !strings.Contains(got, "Patched with sys_arm64.s.patch") {
		t.Errorf("vendored file does not record that it was patched:\n%s", firstLines(got, 4))
	}
	// The unpatched arch must be untouched, so a patch cannot leak across files.
	if other := readFile(t, filepath.Join(o.out, "vendor_sys_amd64.s")); strings.Contains(other, "test patch marker") {
		t.Error("patch for sys_arm64.s also modified sys_amd64.s")
	}

	cmd := exec.Command("go", "build", "-mod=mod", "./internal/ffi")
	cmd.Dir = mod
	cmd.Env = append(os.Environ(), "GOOS=darwin", "GOARCH=arm64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("patched eject does not assemble: %v\n%s", err, out)
	}
}

// TestPuregoV011PR539Patch verifies that the bundled purego#539 backport patch
// applies cleanly with zero fuzz against v0.11.3 and assembles on both darwin
// and linux arm64.
func TestPuregoV011PR539Patch(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects and assembles a module")
	}
	const ver = "v0.11.3"
	mod := t.TempDir()
	writeFile(t, filepath.Join(mod, "go.mod"),
		"module example.com/patched\n\ngo 1.23\n\nrequire github.com/ebitengine/purego "+ver+"\n")
	dl := exec.Command("go", "mod", "download", puregoPath)
	dl.Dir = mod
	if out, err := dl.CombinedOutput(); err != nil {
		t.Fatalf("go mod download: %v\n%s", err, out)
	}
	patchDir := filepath.Join("patches", "purego-"+ver)

	o := patchOptions(t, mod, patchDir)
	o.puregoVersion = ver
	if err := run(o); err != nil {
		t.Fatalf("eject with %s: %v", patchDir, err)
	}

	got := readFile(t, filepath.Join(o.out, "vendor_sys_arm64.s"))
	for _, want := range []string{
		"MOVD PTR_ADDRESS(RSP), R2 // reload (R2 clobbered by call)",
		"ADD  $STACK_SIZE, RSP",
		"Patched with sys_arm64.s.patch",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("vendor_sys_arm64.s missing %q:\n%s", want, got)
		}
	}

	for _, goos := range []string{"darwin", "linux"} {
		cmd := exec.Command("go", "build", "-mod=mod", "./internal/ffi")
		cmd.Dir = mod
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=arm64", "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s/arm64 patched eject does not assemble: %v\n%s", goos, err, out)
		}
	}
}

// TestPatchContextMismatch is what the feature is for: when purego moves out from
// under a patch, the eject fails instead of quietly emitting unpatched assembly or
// landing the hunk somewhere that still assembles.
func TestPatchContextMismatch(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	mod := newPatchModule(t)
	const stale = `--- a/sys_arm64.s
+++ b/sys_arm64.s
@@ -6,2 +6,3 @@
 #include "a_header_purego_does_not_have.h"
+// never applied
 #include "go_asm.h"
`
	patchDir := writePatchDir(t, map[string]string{"sys_arm64.s.patch": stale})

	err := run(patchOptions(t, mod, patchDir))
	if err == nil {
		t.Fatal("expected an error when the patch context does not match")
	}
	if !strings.Contains(err.Error(), "sys_arm64.s.patch") {
		t.Errorf("error does not name the failing patch: %v", err)
	}
}

// TestPatchUnused fails an eject whose patch matched no vendored file. A patch
// that silently applies to nothing looks like a change that shipped and is not one.
func TestPatchUnused(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	mod := newPatchModule(t)
	patchDir := writePatchDir(t, map[string]string{"sys_riscv64.s.patch": markerPatch})

	err := run(patchOptions(t, mod, patchDir))
	if err == nil {
		t.Fatal("expected an error for a patch that applied to nothing")
	}
	if !strings.Contains(err.Error(), "sys_riscv64.s.patch") {
		t.Errorf("error does not name the unused patch: %v", err)
	}
}

// TestPatchDirRejectsNonPatchFile catches a file dropped in -patch under the wrong
// name, which would otherwise be ignored in silence.
func TestPatchDirRejectsNonPatchFile(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	mod := newPatchModule(t)
	patchDir := writePatchDir(t, map[string]string{"sys_arm64.diff": markerPatch})

	err := run(patchOptions(t, mod, patchDir))
	if err == nil {
		t.Fatal("expected an error for a non-.patch file in -patch")
	}
	if !strings.Contains(err.Error(), "sys_arm64.diff") {
		t.Errorf("error does not name the offending file: %v", err)
	}
}

// TestPatchRejectedInLinknameMode checks the flag is refused where it would do
// nothing: linkname mode links against stock purego and vendors no assembly.
func TestPatchRejectedInLinknameMode(t *testing.T) {
	o := options{out: "out", mode: "linkname", patchDir: "patches"}
	if err := o.validate(); err == nil {
		t.Fatal("expected -patch to be rejected in linkname mode")
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}
