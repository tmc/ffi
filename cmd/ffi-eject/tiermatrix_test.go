package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestTierMatrixBuilds ejects every valid tier combination into a throwaway module
// and type-checks it. It exists because three separate tier bugs shipped, all of the
// same shape: a conformance file placed in a tier by what it IMPORTS rather than by
// what it NEEDS, so some combination nobody built failed to compile.
//
// -with-register alone was the third. register_test.go called ffi.Open/ffi.Close,
// which live in the loader tier, so a register-only eject did not build. Reviewing
// each file's imports by hand caught the first two and missed this one; building
// every combination is the check that does not depend on anyone noticing.
//
// go vet rather than go build: the conformance files are external tests, which a
// plain build does not compile at all — that is precisely how the bug stayed hidden.
func TestTierMatrixBuilds(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects and type-checks five modules")
	}
	if runtime.GOOS == "windows" {
		t.Skip("ejected conformance suite is Unix-tagged")
	}

	const puregoVersion = "v0.11.0-alpha.6"
	repo := repoRoot(t)

	// Inline mode always emits its own loader and rejects the reflection tier, so it
	// contributes exactly one combination rather than four.
	cases := []struct {
		name         string
		mode         string
		withLoader   bool
		withRegister bool
	}{
		{name: "linkname", mode: "linkname"},
		{name: "linkname_loader", mode: "linkname", withLoader: true},
		{name: "linkname_register", mode: "linkname", withRegister: true},
		{name: "linkname_loader_register", mode: "linkname", withLoader: true, withRegister: true},
		{name: "inline", mode: "inline"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			// The require is an eject-time precondition even for inline mode, which
			// vendors purego's trampoline out of the module cache; go mod tidy drops
			// it again afterwards, which is what inline's zero-dep claim means.
			writeFile(t, filepath.Join(dir, "go.mod"),
				"module example.com/"+tc.name+"\n\ngo 1.23\n\nrequire github.com/ebitengine/purego "+puregoVersion+"\n")

			o := options{
				src:             repo,
				mod:             dir,
				out:             filepath.Join(dir, "internal", "ffi"),
				pkg:             "ffi",
				mode:            tc.mode,
				puregoVersion:   puregoVersion,
				withConformance: true,
				withLoader:      tc.withLoader,
				withRegister:    tc.withRegister,
			}
			if tc.mode == "inline" {
				o.prefix = "ejm"
				// Inline reads purego's source, so the module must be in the cache,
				// not merely required.
				dl := exec.Command("go", "mod", "download", puregoPath)
				dl.Dir = dir
				if out, err := dl.CombinedOutput(); err != nil {
					t.Fatalf("go mod download: %v\n%s", err, out)
				}
			}
			if err := run(o); err != nil {
				t.Fatalf("eject: %v", err)
			}

			cmd := exec.Command("go", "vet", "-mod=mod", "./...")
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("go vet: %v\n%s", err, out)
			}

			if tc.mode == "inline" {
				assertNoPuregoDep(t, dir)
			}
		})
	}
}

// assertNoPuregoDep checks that an inline eject leaves no purego edge in the module
// graph. Emitting a conformance file that imports purego would build fine here and
// silently reintroduce the dependency inline mode exists to avoid.
func assertNoPuregoDep(t *testing.T, dir string) {
	t.Helper()
	tidy := exec.Command("go", "mod", "tidy")
	tidy.Dir = dir
	if out, err := tidy.CombinedOutput(); err != nil {
		t.Fatalf("go mod tidy: %v\n%s", err, out)
	}
	list := exec.Command("go", "list", "-m", "-f", "{{.Path}}", "all")
	list.Dir = dir
	out, err := list.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -m all: %v\n%s", err, out)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.TrimSpace(line) == puregoPath {
			t.Errorf("inline eject still depends on %s", puregoPath)
		}
	}
}
