package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// inlineTargets is every GOOS/GOARCH pair inline mode can emit a working bridge
// for: the four unixes on both architectures purego's syscallX trampoline covers,
// plus Windows, whose arm64 half goes through the same trampoline and whose amd64
// half goes through call_windows_amd64.go.
//
// A -target outside this set is refused rather than emitted empty, because the
// failure would otherwise surface as a link error in the consumer's build with
// nothing to connect it back to the eject.
var inlineTargets = map[string][]string{
	"darwin":  {"amd64", "arm64"},
	"freebsd": {"amd64", "arm64"},
	"linux":   {"amd64", "arm64"},
	"netbsd":  {"amd64", "arm64"},
	"windows": {"amd64", "arm64"},
}

// targetSet is the platforms an eject is for. The zero value is not usable; use
// parseTargets, whose empty input means every supported platform — the default,
// and what ffi-eject did before -target existed.
//
// Narrowing matters because inline mode vendors assembly per architecture and a
// dynamic-import file per GOOS. A consumer shipping only darwin/arm64 otherwise
// carries an amd64 trampoline, an ABI header, and three dlfcn files for systems it
// does not build for — all of it code they are on the hook to review and re-verify
// on every purego bump.
//
// Only the file set narrows. The build tags on the files that remain are left as
// upstream wrote them, so they still name platforms whose files were dropped; a
// build for one of those fails to link rather than failing to compile. Rewriting
// tags to match would mean rewriting them in copied tmc/ffi sources too, which
// trades a clear link error for a subtler kind of drift from upstream.
type targetSet struct {
	goos   map[string]bool
	goarch map[string]bool
}

// parseTargets reads a comma-separated list of GOOS/GOARCH pairs. An empty spec
// selects everything inline mode supports.
func parseTargets(spec string) (*targetSet, error) {
	ts := &targetSet{goos: map[string]bool{}, goarch: map[string]bool{}}
	if strings.TrimSpace(spec) == "" {
		for goos, arches := range inlineTargets {
			ts.goos[goos] = true
			for _, a := range arches {
				ts.goarch[a] = true
			}
		}
		return ts, nil
	}

	for _, pair := range strings.Split(spec, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		goos, goarch, ok := strings.Cut(pair, "/")
		if !ok {
			return nil, fmt.Errorf("-target %q: want GOOS/GOARCH pairs, e.g. darwin/arm64,linux/amd64", pair)
		}
		arches, ok := inlineTargets[goos]
		if !ok {
			return nil, fmt.Errorf("-target %q: inline mode supports %s", pair, supportedGOOS())
		}
		if !slices.Contains(arches, goarch) {
			return nil, fmt.Errorf("-target %q: inline mode supports %s on %s", pair, strings.Join(arches, ", "), goos)
		}
		ts.goos[goos] = true
		ts.goarch[goarch] = true
	}
	if len(ts.goos) == 0 {
		return nil, fmt.Errorf("-target names no platforms")
	}
	return ts, nil
}

// list returns the selected GOOS/GOARCH pairs, sorted, for the README and the
// dry-run plan. A pair is selected when both halves are, which is why an eject for
// darwin/arm64 plus linux/amd64 also covers darwin/amd64: the vendored files are
// per-GOOS and per-arch, not per-pair, so the cross terms come along for free.
func (ts *targetSet) list() []string {
	var out []string
	for goos, arches := range inlineTargets {
		if !ts.goos[goos] {
			continue
		}
		for _, a := range arches {
			if ts.goarch[a] {
				out = append(out, goos+"/"+a)
			}
		}
	}
	slices.Sort(out)
	return out
}

// isAll reports whether every supported platform is selected, so callers can skip
// describing a narrowing that did not happen.
func (ts *targetSet) isAll() bool {
	for goos, arches := range inlineTargets {
		if !ts.goos[goos] {
			return false
		}
		for _, a := range arches {
			if !ts.goarch[a] {
				return false
			}
		}
	}
	return true
}

// listTemplate asks go list for every file the build would actually use for the
// GOOS/GOARCH in the environment. HFiles is what carries the vendored assembly
// headers; the test files are what carries the conformance suite.
//
// Each name is emitted with its package directory, because the plan is no longer
// a single package: -with-fakecgo puts a second one under internal/fakecgo, and a
// bare basename could not tell the two apart. prune relativizes the directory
// against the scratch module to recover the plan's own file name.
const listTemplate = `{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}
{{end}}{{range .CgoFiles}}{{$d}}/{{.}}
{{end}}{{range .SFiles}}{{$d}}/{{.}}
{{end}}{{range .HFiles}}{{$d}}/{{.}}
{{end}}{{range .TestGoFiles}}{{$d}}/{{.}}
{{end}}{{range .XTestGoFiles}}{{$d}}/{{.}}
{{end}}`

// prune drops planned files that no selected target builds.
//
// The build constraints are the authority, and go list is what reads them the way
// the real build will. The alternative — a table in this package mapping file
// names to platforms — is a second copy of knowledge that already exists in the
// //go:build lines, and the two would drift the first time a tag changed.
//
// The plan is written to a scratch module and listed once per selected target,
// with CGO_ENABLED both on and off, because some of the emitted files are selected
// by the cgo tag rather than by platform (vendor_cgo.go against vendor_cgo0_stub.go,
// and purego's dlfcn stubs). A file kept by any of those configurations stays.
//
// Files go list does not classify — the go.mod fragment and the README — are not
// part of any build and always stay.
func (ts *targetSet) prune(plan []plannedFile) ([]plannedFile, error) {
	if ts.isAll() {
		return plan, nil
	}

	dir, err := os.MkdirTemp("", "ffi-eject-plan-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	// go list reports resolved directories, and the system temp dir is a symlink on
	// macOS (/var -> /private/var). Resolving here keeps the paths it prints
	// relativizable against this one; without it every file looks unclaimed and the
	// prune drops the whole plan.
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}

	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module ffiejectplan\n\ngo 1.23\n"), 0o644); err != nil {
		return nil, err
	}
	for _, f := range plan {
		if f.content == "" || !isBuildInput(f.name) {
			continue
		}
		dst := filepath.Join(dir, f.name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dst, []byte(f.content), 0o644); err != nil {
			return nil, err
		}
	}

	keep := make(map[string]bool)
	for _, target := range ts.list() {
		goos, goarch, _ := strings.Cut(target, "/")
		for _, cgo := range []string{"0", "1"} {
			// -e so a configuration that matches no Go files reports itself
			// instead of failing the run; that is a real answer, not an error.
			cmd := exec.Command("go", "list", "-e", "-f", listTemplate, "./...")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED="+cgo)
			out, err := cmd.Output()
			if err != nil {
				return nil, fmt.Errorf("go list for %s (CGO_ENABLED=%s): %w", target, cgo, err)
			}
			for _, abs := range strings.Fields(string(out)) {
				// go list reports absolute paths; the plan names files relative to
				// the output directory, which is what the scratch module mirrors.
				name, err := filepath.Rel(dir, abs)
				if err != nil {
					continue
				}
				keep[filepath.ToSlash(name)] = true
			}
		}
	}

	var pruned []plannedFile
	for _, f := range plan {
		if !isBuildInput(f.name) || keep[f.name] {
			pruned = append(pruned, f)
		}
	}
	return pruned, nil
}

// isBuildInput reports whether go list has an opinion about a file. Everything
// else the plan emits is documentation or a fragment for the consumer to paste.
func isBuildInput(name string) bool {
	switch filepath.Ext(name) {
	case ".go", ".s", ".h":
		return true
	}
	return false
}

func supportedGOOS() string {
	var out []string
	for goos := range inlineTargets {
		out = append(out, goos)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// readmeSection describes a narrowed eject in the emitted README, so a reader can
// tell a pruned package from one that lost files some other way.
func (ts *targetSet) readmeSection() string {
	if ts.isAll() {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Targets\n\nThis package was ejected with -target, so it carries only the files the\n")
	b.WriteString("selected platforms build:\n\n")
	for _, t := range ts.list() {
		b.WriteString("  - " + t + "\n")
	}
	b.WriteString("\nWhich files those are was decided by go list reading the build constraints,\n" +
		"not by a list in ffi-eject. Build tags on the remaining files are unchanged and\n" +
		"still name platforms that were pruned, so building for one of those fails to\n" +
		"link; re-run ffi-eject with a wider -target to get them back.\n")
	return b.String()
}
