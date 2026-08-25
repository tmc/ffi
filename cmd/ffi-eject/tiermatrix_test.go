package main

import (
	"os"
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

	const puregoVersion = "v0.11.0-alpha.9"
	repo := repoRoot(t)

	// Inline mode always emits its own loader and rejects the reflection tier, so it
	// contributes exactly one combination rather than four.
	cases := []struct {
		name          string
		mode          string
		withLoader    bool
		withRegister  bool
		withFakecgo   bool
		withCallbacks bool
		// cgo lists the CGO_ENABLED settings this combination must type-check
		// under. It is per-case rather than global because the modes differ in
		// which settings they support at all: inline mode without -with-fakecgo
		// has no cgo=0 bootstrap and says so at init.
		cgo []string
	}{
		{name: "linkname", mode: "linkname", cgo: []string{"0", "1"}},
		{name: "linkname_loader", mode: "linkname", withLoader: true, cgo: []string{"0", "1"}},
		{name: "linkname_register", mode: "linkname", withRegister: true, cgo: []string{"0", "1"}},
		{name: "linkname_loader_register", mode: "linkname", withLoader: true, withRegister: true, cgo: []string{"0", "1"}},
		{name: "inline", mode: "inline", cgo: []string{"1"}},
		{name: "inline_fakecgo", mode: "inline", withFakecgo: true, cgo: []string{"0", "1"}},
		{name: "inline_callbacks", mode: "inline", withCallbacks: true, cgo: []string{"1"}},
		{name: "inline_fakecgo_callbacks", mode: "inline", withFakecgo: true, withCallbacks: true, cgo: []string{"0", "1"}},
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
				withFakecgo:     tc.withFakecgo,
				withCallbacks:   tc.withCallbacks,
			}
			if tc.mode == "inline" {
				o.prefix = "ejm"
				if tc.withCallbacks {
					o.maxCallbacks = defaultMaxCallbacks
				}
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

			for _, cgo := range tc.cgo {
				t.Run("cgo"+cgo, func(t *testing.T) {
					cmd := exec.Command("go", "vet", "-mod=mod", "./...")
					cmd.Dir = dir
					cmd.Env = append(os.Environ(), "CGO_ENABLED="+cgo)
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("go vet with CGO_ENABLED=%s: %v\n%s", cgo, err, out)
					}
				})
			}

			if tc.mode == "inline" {
				assertNoPuregoDep(t, dir)
			}
		})
	}
}

// TestInlineCrossBuilds assembles an inline eject for every GOOS/GOARCH its build
// tags claim. It exists because inline mode shipped unbuildable on all four amd64
// unixes: purego's sys_amd64.s includes abi_amd64.h, a header that lives in the
// purego module rather than on the assembler's include path, and the eject vendored
// the assembly without it. sys_arm64.s includes no local header, so a gate that
// only built the host arch — an arm64 Mac — saw nothing wrong.
//
// Cross-building is what makes this cheap enough to be a gate: assembling is what
// catches a missing header, and assembling does not need the target platform.
func TestInlineCrossBuilds(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects and cross-assembles ten targets")
	}

	const puregoVersion = "v0.11.0-alpha.9"
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"),
		"module example.com/crossbuild\n\ngo 1.23\n\nrequire github.com/ebitengine/purego "+puregoVersion+"\n")
	dl := exec.Command("go", "mod", "download", puregoPath)
	dl.Dir = dir
	if out, err := dl.CombinedOutput(); err != nil {
		t.Fatalf("go mod download: %v\n%s", err, out)
	}

	o := options{
		src:           repoRoot(t),
		mod:           dir,
		out:           filepath.Join(dir, "internal", "ffi"),
		pkg:           "ffi",
		mode:          "inline",
		prefix:        "ejx",
		puregoVersion: puregoVersion,
	}
	if err := run(o); err != nil {
		t.Fatalf("eject: %v", err)
	}

	// The set dispatch_inline.go's build tag claims: (amd64|arm64) on the four
	// unixes, plus windows/arm64. windows/amd64 is included because the ejected
	// bridge carries call_windows_amd64.go for it.
	for _, target := range []string{
		"darwin/amd64", "darwin/arm64",
		"linux/amd64", "linux/arm64",
		"freebsd/amd64", "freebsd/arm64",
		"netbsd/amd64", "netbsd/arm64",
		"windows/amd64", "windows/arm64",
	} {
		goos, goarch, _ := strings.Cut(target, "/")
		t.Run(goos+"_"+goarch, func(t *testing.T) {
			cmd := exec.Command("go", "build", "-mod=mod", "./internal/ffi")
			cmd.Dir = dir
			// CGO_ENABLED=0 so no cross C toolchain is needed. Inline mode's
			// cgo0 stub panics at init under that setting, but this gate is
			// about assembling and type-checking, which it does either way.
			cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("go build for %s: %v\n%s", target, err, out)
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
