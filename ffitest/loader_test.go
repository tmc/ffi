// Tests for the loader tier's typed layer: candidate search, which candidate won,
// same-file idempotence, and the inspectable partial bind.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffitest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/ffi"
)

const srcLoader = `#include <stdint.h>
int64_t loader_add(int64_t a, int64_t b){ return a + b; }`

// TestLoadPicksFirstWorkingCandidate checks the ordering contract and Path. The
// dynamic loader does not search on its own, so the candidate list is the search,
// and which entry won is what a wrong-variant report needs to name.
func TestLoadPicksFirstWorkingCandidate(t *testing.T) {
	lib := buildDylib(t, srcLoader)
	missing := filepath.Join(t.TempDir(), "absent.dylib")

	l, err := ffi.Load([]string{missing, lib}, ffi.Transient())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	defer l.Close()

	want, err := filepath.EvalSymlinks(lib)
	if err != nil {
		t.Fatal(err)
	}
	if l.Path() != want {
		t.Errorf("Path = %q, want %q", l.Path(), want)
	}
	fn, err := l.Sym("loader_add")
	if err != nil {
		t.Fatalf("Sym: %v", err)
	}
	var args [ffi.MaxArgs]uintptr
	args[0], args[1] = 2, 3
	if r1, _, _ := ffi.Call(fn, 2, &args, 0); r1 != 5 {
		t.Errorf("loader_add(2,3) = %d, want 5", r1)
	}
}

// TestLoadNoCandidateReports checks that a total failure names every candidate it
// tried, rather than only the last error.
func TestLoadNoCandidateReports(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.dylib")
	b := filepath.Join(dir, "b.dylib")

	_, err := ffi.Load([]string{a, b})
	if err == nil {
		t.Fatal("Load of two absent candidates succeeded")
	}
	for _, want := range []string{a, b} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention candidate %q: %v", want, err)
		}
	}

	if _, err := ffi.Load(nil); err == nil {
		t.Error("Load with no candidates succeeded")
	}
}

// TestLoadCandidateError checks that failed candidates are wrapped in
// *ffi.CandidateError with both the caller-supplied Path and the symlink-resolved
// Resolved path preserved for errors.As inspection.
func TestLoadCandidateError(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "not-a-library.so")
	if err := os.WriteFile(bad, []byte("not an elf or mach-o binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "alias.so")
	if err := os.Symlink(bad, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	wantResolved, err := filepath.EvalSymlinks(bad)
	if err != nil {
		t.Fatal(err)
	}

	_, err = ffi.Load([]string{link})
	if err == nil {
		t.Fatal("Load of invalid binary succeeded")
	}
	var ce *ffi.CandidateError
	if !errors.As(err, &ce) {
		t.Fatalf("errors.As(err, &CandidateError) = false for %T: %v", err, err)
	}
	if ce.Path != link {
		t.Errorf("CandidateError.Path = %q, want %q", ce.Path, link)
	}
	if ce.Resolved != wantResolved {
		t.Errorf("CandidateError.Resolved = %q, want %q", ce.Resolved, wantResolved)
	}
	if ce.Err == nil {
		t.Error("CandidateError.Err is nil")
	}
	if errors.Unwrap(ce) != ce.Err {
		t.Errorf("errors.Unwrap(ce) = %v, want %v", errors.Unwrap(ce), ce.Err)
	}
}

// TestLoadSameFileIsOneLibrary is the single-image guard. Two paths reaching one
// file must yield one handle: duplicate images of a library split whatever
// process-wide state it owns, and the resulting crash surfaces far from the load.
//
// The paths differ as strings and agree only under stat, which is why identity is
// os.SameFile — and why the documented remedy for a duplicate is to symlink them.
func TestLoadSameFileIsOneLibrary(t *testing.T) {
	lib := buildDylib(t, srcLoader)
	link := filepath.Join(t.TempDir(), "alias.dylib")
	if err := os.Symlink(lib, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	first, err := ffi.Load([]string{lib}, ffi.Transient())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	defer first.Close()

	second, err := ffi.Load([]string{link}, ffi.Transient())
	if err != nil {
		t.Fatalf("Load via symlink: %v", err)
	}
	if second != first {
		t.Fatalf("symlinked path produced a second Library (%p vs %p); the same file "+
			"is now loaded twice", second, first)
	}
}

// TestProcessScopeSeesAGloballyLoadedLibrary covers the case Load cannot express: a
// symbol whose providing library is loaded by someone else, later, by a path this
// caller does not know. Loading it here stands in for that other component; what is
// under test is that the process scope then resolves the symbol without being told
// where it came from.
func TestProcessScopeSeesAGloballyLoadedLibrary(t *testing.T) {
	l, err := ffi.Load([]string{buildDylib(t, srcLoader)}, ffi.Transient())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	defer l.Close()

	fn, err := ffi.Process().Sym("loader_add")
	if err != nil {
		t.Fatalf("Process().Sym: %v", err)
	}
	var args [ffi.MaxArgs]uintptr
	args[0], args[1] = 2, 3
	if r1, _, _ := ffi.Call(fn, 2, &args, 0); r1 != 5 {
		t.Errorf("loader_add(2,3) through the process scope = %d, want 5", r1)
	}

	if _, err := ffi.Process().Sym("loader_absent"); err == nil {
		t.Error("Process().Sym resolved a symbol that exists in no loaded image")
	}
	// Closing the process scope must fail rather than hand a pseudo-handle to
	// dlclose, which is not a defined operation on one.
	if err := ffi.Process().Close(); err == nil {
		t.Error("Close of the process scope succeeded")
	}
}

// TestSymsReportsWhatItSkipped checks the inspectable partial bind. Tolerating a
// missing symbol is reasonable; doing it invisibly is not, because the first call
// through a symbol that was never bound is indistinguishable from a caller bug.
func TestSymsReportsWhatItSkipped(t *testing.T) {
	l, err := ffi.Load([]string{buildDylib(t, srcLoader)}, ffi.Transient())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	defer l.Close()

	found, skipped := l.Syms([]string{"loader_add", "loader_absent"})
	if _, ok := found["loader_add"]; !ok {
		t.Error("Syms did not resolve loader_add")
	}
	if _, ok := found["loader_absent"]; ok {
		t.Error("Syms resolved a symbol that does not exist")
	}
	if len(skipped) != 1 || skipped[0].Name != "loader_absent" {
		t.Fatalf("skipped = %+v, want one entry for loader_absent", skipped)
	}
	if skipped[0].Err == nil {
		t.Error("skipped entry carries no error; the dlsym text is what distinguishes " +
			"a missing symbol from a wrong image")
	}
}
