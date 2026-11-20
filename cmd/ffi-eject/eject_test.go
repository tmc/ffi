package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestEjectLinknameEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test builds a Unix shared library")
	}
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("cc not found")
	}

	repo := repoRoot(t)
	dir := t.TempDir()
	puregoVersion := "v0.11.3"
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/ejecttest\n\ngo 1.23\n\nrequire github.com/ebitengine/purego "+puregoVersion+"\n")

	err := run(options{
		src:           repo,
		mod:           repo,
		out:           filepath.Join(dir, "internal", "ffi"),
		pkg:           "ffi",
		mode:          "linkname",
		puregoVersion: puregoVersion,
		withWrappers:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(dir, "pow_test.go"), `package ejecttest

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ebitengine/purego"

	"example.com/ejecttest/internal/ffi"
)

func TestEjectedPowf(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "pow.c")
	if err := os.WriteFile(src, []byte("float wrap_powf(float x, float y){ return __builtin_powf(x, y); }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	lib := filepath.Join(dir, "libpow"+ext)
	ccArgs := []string{"-shared", "-fPIC", "-o", lib, src}
	if runtime.GOOS == "darwin" {
		// Under Rosetta the test binary is amd64 while cc defaults to the host's
		// arm64, and dlopen then rejects the library as an incompatible
		// architecture. Name the architecture the binary was built for.
		arch := runtime.GOARCH
		if arch == "amd64" {
			arch = "x86_64"
		}
		ccArgs = append([]string{"-arch", arch}, ccArgs...)
	}
	if out, err := exec.Command("cc", ccArgs...).CombinedOutput(); err != nil {
		t.Fatalf("cc: %v\n%s", err, out)
	}
	// Resolve with purego directly: the default eject does not include the
	// Open/Sym/Close tier (see -with-loader), and this is how consumers load.
	h, err := purego.Dlopen(lib, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	fn, err := purego.Dlsym(h, "wrap_powf")
	if err != nil {
		t.Fatal(err)
	}
	if got := ffi.Call0Float32x2(fn, 2, 10); got != 1024 {
		t.Fatalf("powf(2, 10) = %v, want 1024", got)
	}
}
`)

	cmd := exec.Command("go", "test", "-mod=mod", "./...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ejected module go test: %v\n%s", err, out)
	}
}

func TestEjectInlineCoexistsWithPurego(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("inline coexistence is proven and gated on darwin")
	}
	repo := repoRoot(t)
	dir := t.TempDir()
	puregoVersion := "v0.11.3"
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/inlinecoexist\n\ngo 1.25.0\n\nrequire github.com/ebitengine/purego "+puregoVersion+"\n")

	err := run(options{
		src:           repo,
		mod:           repo,
		out:           filepath.Join(dir, "internal", "ffi"),
		pkg:           "ffi",
		mode:          "inline",
		prefix:        "forkffi_",
		puregoVersion: puregoVersion,
		withWrappers:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertInlineZeroDep(t, filepath.Join(dir, "internal", "ffi"))
	assertPrefixedDynamicImport(t, filepath.Join(dir, "internal", "ffi", "vendor_dlfcn_darwin.go"))

	writeFile(t, filepath.Join(dir, "main.go"), `package main

import (
	"fmt"

	"github.com/ebitengine/purego"
	fork "example.com/inlinecoexist/internal/ffi"
)

func main() {
	h, err := purego.Dlopen("libSystem.dylib", purego.RTLD_NOW)
	if err != nil {
		panic(err)
	}
	pow, err := fork.Open("libSystem.dylib")
	if err != nil {
		panic(err)
	}
	fn, err := fork.Sym(pow, "powf")
	if err != nil {
		panic(err)
	}
	fmt.Printf("purego=%v fork=%v\n", h != 0, fork.Call0Float32x2(fn, 2, 10))
}

`)
	cmd := exec.Command("go", "run", "-mod=mod", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inline coexistence failed: %v\n%s", err, out)
	}
	if got := string(out); !strings.Contains(got, "purego=true fork=1024") {
		t.Fatalf("inline coexistence output = %q, want purego=true fork=1024", got)
	}
}

// TestInlineConformanceABIGuardRuns proves the inline conformance ABI guard
// resolves its fixture through the ejected loader and executes the vendored
// trampoline. A plan or vet test cannot catch a broken dispatch path here.
func TestInlineConformanceABIGuardRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the ABI conformance guard builds a Unix shared library")
	}
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("cc not found")
	}

	repo := repoRoot(t)
	dir := t.TempDir()
	const puregoVersion = "v0.11.3"
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/inlineabiguard\n\ngo 1.23\n\nrequire github.com/ebitengine/purego "+puregoVersion+"\n")
	download := exec.Command("go", "mod", "download", puregoPath)
	download.Dir = dir
	if out, err := download.CombinedOutput(); err != nil {
		t.Fatalf("go mod download: %v\n%s", err, out)
	}

	out := filepath.Join(dir, "internal", "ffi")
	if err := run(options{
		src: repo, mod: dir, out: out, pkg: "ffi", mode: "inline", prefix: "abi_",
		puregoVersion: puregoVersion, withConformance: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "conformance_abi_guard_test.go")); err != nil {
		t.Fatalf("inline eject did not emit the ABI conformance guard: %v", err)
	}

	runGuard := func() ([]byte, error) {
		cmd := exec.Command("go", "test", "-mod=mod", "-run", "^TestABI(Reuse|AllocBudget)$", "-count=1", "./internal/ffi")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=1")
		return cmd.CombinedOutput()
	}
	if got, err := runGuard(); err != nil {
		t.Fatalf("inline ABI conformance guard: %v\n%s", err, got)
	}

	// Positive control: corrupt the ejected funnel after the package has passed.
	// The ABI guard must then fail at run time, proving this gate is not merely
	// compiling a test that never reaches the vendored trampoline.
	path := filepath.Join(out, "dispatch_inline.go")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	needle := "r1, r2, r3, rf1 = s.a1, s.a2, s.a3, s.f1"
	if !strings.Contains(string(src), needle) {
		t.Fatalf("positive-control needle missing from %s", path)
	}
	broken := strings.Replace(string(src), needle, "r1, r2, r3, rf1 = 0, 0, 0, 0", 1)
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := runGuard(); err == nil {
		t.Fatalf("corrupted ejected funnel passed the ABI conformance guard:\n%s", got)
	}
}

func assertInlineZeroDep(t *testing.T, dir string) {
	t.Helper()
	fragment, err := os.ReadFile(filepath.Join(dir, "go.mod.fragment"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fragment), "require github.com/ebitengine/purego") {
		t.Fatalf("inline go.mod.fragment mentions purego:\n%s", fragment)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), `"github.com/ebitengine/purego"`) {
			t.Fatalf("%s imports purego in inline mode", e.Name())
		}
	}
}

// TestEjectedDispatchReentrancySafe guards the pooled argument-block lifecycle.
// Both ejected dispatch files must keep an entry checked out through the C call
// and result copy, and must not put the entry back while it is still in flight.
func TestEjectedDispatchReentrancySafe(t *testing.T) {
	repo := repoRoot(t)
	puregoVersion := "v0.11.3"

	for _, tc := range []struct {
		mode, prefix, file string
	}{
		{"linkname", "", "dispatch_purego.go"},
		{"inline", "ejt_", "dispatch_inline.go"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "ffi")
			if err := run(options{
				src:           repo,
				mod:           repo,
				out:           out,
				pkg:           "ffi",
				mode:          tc.mode,
				prefix:        tc.prefix,
				puregoVersion: puregoVersion,
			}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(out, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			src := string(data)
			// A //go:noescape pragma on runtime_cgocall keeps the struct on the
			// stack, which corrupts under a stack move (see dispatch_purego.go).
			// Match the directive as a full line, not the word in explanatory prose.
			for _, line := range strings.Split(src, "\n") {
				if strings.TrimSpace(line) == "//go:noescape" {
					t.Errorf("%s ejected %s has a //go:noescape pragma; runtime_cgocall must let its arg escape to the heap (Finding B)", tc.mode, tc.file)
				}
			}
			if !strings.Contains(src, "var syscallArgsPool = sync.Pool") {
				t.Errorf("%s ejected %s: missing syscallArgsPool", tc.mode, tc.file)
			}
			get := strings.Index(src, "s := syscallArgsPool.Get()")
			call := strings.Index(src, "runtime_cgocall(tramp, unsafe.Pointer(s))")
			copyResult := strings.Index(src, "r1, r2, r3, rf1 = s.a1, s.a2, s.a3, s.f1")
			put := strings.Index(src, "syscallArgsPool.Put(s)")
			if !(0 <= get && get < call && call < copyResult && copyResult < put) {
				t.Errorf("%s ejected %s: want pool Get < cgocall < result copy < Put", tc.mode, tc.file)
			}
		})
	}
}

// TestEjectedFakecgoAssert checks that linkname mode emits a build-tagged assertion
// making the cgo=0 fakecgo dependency explicit: a //go:build !cgo file that links
// runtime.iscgo and fails at init if fakecgo did not bootstrap.
func TestEjectedFakecgoAssert(t *testing.T) {
	repo := repoRoot(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "ffi")
	if err := run(options{
		src:           repo,
		mod:           repo,
		out:           out,
		pkg:           "ffi",
		mode:          "linkname",
		puregoVersion: "v0.11.3",
	}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(out, "fakecgo_assert.go"))
	if err != nil {
		t.Fatalf("linkname mode did not emit fakecgo_assert.go: %v", err)
	}
	src := string(data)

	// The assert must be cgo=0 only — under cgo=1 the real cgocall bootstrap runs.
	if !hasBuildLine(src, "//go:build !cgo") {
		t.Errorf("fakecgo_assert.go missing //go:build !cgo tag:\n%s", src)
	}
	if !strings.Contains(src, "//go:linkname ejectedIsCgo runtime.iscgo") {
		t.Error("fakecgo_assert.go does not link runtime.iscgo, so it cannot detect a missing fakecgo bootstrap")
	}
	if !strings.Contains(src, "func init()") || !strings.Contains(src, "panic(") {
		t.Error("fakecgo_assert.go does not panic at init when the bootstrap is absent")
	}
	if !strings.Contains(src, "package ffi") {
		t.Error("fakecgo_assert.go is not in the ejected package")
	}
}

// TestEjectedInlineCgoZeroStub checks that inline mode emits a //go:build !cgo stub
// that panics at init, since inline mode does not vendor fakecgo and cannot run under
// CGO_ENABLED=0.
func TestEjectedInlineCgoZeroStub(t *testing.T) {
	dir := newPatchModule(t)
	o := patchOptions(t, dir, "")
	o.prefix = "ejt_"
	o.withErrno = true
	o.withRegister = true
	o.withConformance = true
	if err := run(o); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(o.out, "vendor_cgo0_stub.go"))
	if err != nil {
		t.Fatalf("inline mode did not emit vendor_cgo0_stub.go: %v", err)
	}
	src := string(data)
	if !strings.Contains(src, "//go:build !cgo") {
		t.Errorf("vendor_cgo0_stub.go missing //go:build !cgo tag:\n%s", src)
	}
	if strings.Contains(src, "func init()") || strings.Contains(src, "panic(") {
		t.Errorf("vendor_cgo0_stub.go must not panic at init under cgo=0:\n%s", src)
	}
	cmd := exec.Command("go", "test", "-v", "-count=1", "./internal/ffi")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off")
	if testOut, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("CGO_ENABLED=0 go test ./internal/ffi failed: %v\n%s", err, testOut)
	} else if !strings.Contains(string(testOut), "--- PASS: TestCgo0EntryPointsReturnError") {
		t.Fatalf("CGO_ENABLED=0 test did not pass TestCgo0EntryPointsReturnError:\n%s", testOut)
	}
}

// hasBuildLine reports whether src contains line as a full trimmed line (not as a
// substring of prose).
func hasBuildLine(src, line string) bool {
	for _, l := range strings.Split(src, "\n") {
		if strings.TrimSpace(l) == line {
			return true
		}
	}
	return false
}

func assertPrefixedDynamicImport(t *testing.T, name string) {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "//go:cgo_import_dynamic forkffi_purego_dlopen dlopen ") {
		t.Fatalf("dynamic import local alias was not prefixed correctly:\n%s", text)
	}
	if strings.Contains(text, "forkffi_dlopen \"/usr/lib") {
		t.Fatalf("dynamic import real C symbol was prefixed:\n%s", text)
	}
}

func repoRoot(t testing.TB) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func writeFile(t testing.TB, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// TestLoaderTierIsOptIn pins the default file set: the Open/Sym/Close loader is
// ejected only with -with-loader, so a consumer that resolves symbols through
// purego does not carry a loader it never calls.
func TestLoaderTierIsOptIn(t *testing.T) {
	repo := repoRoot(t)
	base := options{src: repo, mod: repo, pkg: "ffi", mode: "linkname", puregoVersion: "v0.11.3"}

	names := func(o options) map[string]bool {
		o.out = filepath.Join(t.TempDir(), "internal", "ffi")
		plan, err := planLinkname(o)
		if err != nil {
			t.Fatal(err)
		}
		got := make(map[string]bool)
		for _, f := range plan {
			got[f.name] = true
		}
		return got
	}

	def := names(base)
	withLoader := base
	withLoader.withLoader = true
	opt := names(withLoader)

	for _, f := range loaderFiles {
		if def[f] {
			t.Errorf("default plan contains %s; loader must be opt-in", f)
		}
		if !opt[f] {
			t.Errorf("-with-loader plan is missing %s", f)
		}
	}
	// The ABI guard must build without the loader — that was the coupling
	// -with-loader exposed.
	for _, f := range []string{"abi_guard_ejected_test.go", "abi_guard_ejected_unix_test.go"} {
		if !def[f] {
			t.Errorf("default plan is missing %s", f)
		}
	}
}

// TestStampOnCopiedFiles checks that every file copied out of tmc/ffi carries the
// provenance banner, including the assembly (Go asm takes // comments, so the same
// stamp works) and including the loader and register tiers when they are ejected.
// A copy with no banner reads as hand-written code in the consumer's tree.
func TestStampOnCopiedFiles(t *testing.T) {
	repo := repoRoot(t)
	o := options{
		src: repo, mod: repo, pkg: "mlxffi", mode: "linkname",
		puregoVersion: "v0.11.3",
		withLoader:    true, withRegister: true,
		out: filepath.Join(t.TempDir(), "internal", "ffi"),
	}
	plan, err := planLinkname(o)
	if err != nil {
		t.Fatal(err)
	}

	copied := 0
	for _, f := range plan {
		if !strings.HasPrefix(f.origin, "copy:") {
			continue
		}
		copied++
		if !strings.HasPrefix(f.content, "// Code generated by ffi-eject") {
			t.Errorf("%s: no provenance banner\n--- head ---\n%.200s", f.name, f.content)
			continue
		}
		for _, want := range []string{
			"// purego:     v0.11.3",
			"// regenerate: ffi-eject",
			"-pkg mlxffi",
			"-with-loader",
			"-with-register",
		} {
			if !strings.Contains(f.content, want) {
				t.Errorf("%s: banner missing %q", f.name, want)
			}
		}
	}
	// Guard the guard: if the copy set were ever empty the loop above would pass
	// while checking nothing.
	if copied != len(linknameBridgeFiles)+len(loaderFiles)+len(registerFiles) {
		t.Fatalf("copied %d files, want %d", copied, len(linknameBridgeFiles)+len(loaderFiles)+len(registerFiles))
	}
	if !slices.Contains(sourceNames(plan), "stub.s") {
		t.Fatal("plan has no stub.s; the assembly stamp is untested")
	}
}

// sourceNames returns the names of every copied file in the plan.
func sourceNames(plan []plannedFile) []string {
	var out []string
	for _, f := range plan {
		if strings.HasPrefix(f.origin, "copy:") {
			out = append(out, f.name)
		}
	}
	return out
}

// TestVerifyDetectsDrift checks -verify end to end: a freshly written directory
// verifies clean, and each way a copy can drift — an edited file, a deleted one —
// is reported and fails. The clean run is the positive control; without it an
// always-failing verify would pass the drift assertions.
func TestVerifyDetectsDrift(t *testing.T) {
	repo := repoRoot(t)
	out := filepath.Join(t.TempDir(), "internal", "ffi")
	o := options{
		src: repo, mod: repo, pkg: "ffi", mode: "linkname",
		puregoVersion: "v0.11.3", out: out,
	}

	plan, err := planLinkname(o)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePlan(o, plan); err != nil {
		t.Fatal(err)
	}
	if err := verifyPlan(o, plan); err != nil {
		t.Fatalf("freshly written copy does not verify: %v", err)
	}

	// A consumer's own file beside the copy is not drift.
	writeFile(t, filepath.Join(out, "consumer.go"), "package ffi\n\nfunc Local() {}\n")
	if err := verifyPlan(o, plan); err != nil {
		t.Fatalf("unrelated consumer file reported as drift: %v", err)
	}

	// An edited copy is drift.
	edited := filepath.Join(out, "call_funnel.go")
	data, err := os.ReadFile(edited)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(edited, append(data, []byte("\n// local tweak\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	err = verifyPlan(o, plan)
	if err == nil || !strings.Contains(err.Error(), "drifted") {
		t.Fatalf("edited copy: want drift error, got %v", err)
	}
	if err := os.WriteFile(edited, data, 0o644); err != nil {
		t.Fatal(err)
	}

	// A deleted copy is drift.
	if err := os.Remove(filepath.Join(out, "dispatch_purego.go")); err != nil {
		t.Fatal(err)
	}
	if err := verifyPlan(o, plan); err == nil {
		t.Fatal("deleted copy: want drift error, got nil")
	}
}

// TestVerifyDetectsStaleEjectedFile checks the case a real re-eject of mlx-go
// surfaced: a tier goes opt-in, so ffi-eject stops planning files it wrote under
// the previous plan. Nothing deletes them — writePlan only writes — and they
// linger as dead code that still looks generated. mlx-go's open_unix.go and
// open_windows.go were exactly this after -with-loader became opt-in.
//
// The provenance banner is what separates a stale generated file from the
// consumer's own code sitting in the same package, so the two are asserted
// together: same directory, same extension, opposite verdicts.
func TestVerifyDetectsStaleEjectedFile(t *testing.T) {
	repo := repoRoot(t)
	out := filepath.Join(t.TempDir(), "internal", "ffi")

	// Eject WITH the loader, then verify against a plan WITHOUT it — the exact
	// transition, rather than a hand-placed file pretending to be one.
	withLoader := options{
		src: repo, mod: repo, pkg: "ffi", mode: "linkname",
		puregoVersion: "v0.11.3", out: out, withLoader: true,
	}
	plan, err := planLinkname(withLoader)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePlan(withLoader, plan); err != nil {
		t.Fatal(err)
	}

	noLoader := withLoader
	noLoader.withLoader = false
	narrowed, err := planLinkname(noLoader)
	if err != nil {
		t.Fatal(err)
	}

	// Re-eject under the narrowed plan, which is what a consumer actually does.
	// writePlan only writes, so the loader files survive it — that is the bug.
	if err := writePlan(noLoader, narrowed); err != nil {
		t.Fatal(err)
	}
	for _, f := range loaderFiles {
		if _, statErr := os.Stat(filepath.Join(out, f)); statErr != nil {
			t.Fatalf("%s should still be on disk after a narrowed re-eject: %v", f, statErr)
		}
	}

	// The consumer's own file is the negative case: unplanned like the stale ones,
	// but with no banner, so it must be reported as extra rather than failing.
	writeFile(t, filepath.Join(out, "consumer.go"), "package ffi\n\nfunc Local() {}\n")

	err = verifyPlan(noLoader, narrowed)
	if err == nil {
		t.Fatal("stale loader files left by the previous plan were not reported as drift")
	}
	if !strings.Contains(err.Error(), "drifted") {
		t.Fatalf("unexpected error: %v", err)
	}

	// Deleting only the stale files clears it — proving consumer.go was never the
	// thing failing the check.
	for _, f := range loaderFiles {
		if err := os.Remove(filepath.Join(out, f)); err != nil {
			t.Fatal(err)
		}
	}
	if err := verifyPlan(noLoader, narrowed); err != nil {
		t.Fatalf("after deleting the stale files, verify should pass: %v", err)
	}
}

// TestConformanceTiersMatchEjectedSet checks that the emitted conformance suite
// never tests a tier the eject omitted. A suite covering an absent tier does not
// report drift, it fails to compile.
func TestConformanceTiersMatchEjectedSet(t *testing.T) {
	repo := repoRoot(t)
	// The conformance suite is emitted into a consumer module, so -o must resolve to
	// an import path inside -mod. Stand up a throwaway module to eject into.
	mod := t.TempDir()
	writeFile(t, filepath.Join(mod, "go.mod"), "module example.com/conformance\n\ngo 1.23\n\nrequire github.com/ebitengine/purego v0.11.3\n")
	base := options{
		src: repo, mod: mod, pkg: "ffi", mode: "linkname",
		puregoVersion: "v0.11.3", withConformance: true,
	}

	names := func(o options) map[string]bool {
		o.out = filepath.Join(mod, "internal", "ffi")
		plan, err := planLinkname(o)
		if err != nil {
			t.Fatal(err)
		}
		got := make(map[string]bool)
		for _, f := range plan {
			got[f.name] = true
		}
		return got
	}

	def := names(base)
	full := base
	full.withLoader, full.withRegister = true, true
	all := names(full)

	for _, f := range conformanceCore {
		if !def["conformance_"+f] {
			t.Errorf("default plan is missing conformance_%s", f)
		}
	}
	for _, tier := range [][]string{conformanceLoader, conformanceRegister} {
		for _, f := range tier {
			if def["conformance_"+f] {
				t.Errorf("default plan contains conformance_%s for a tier it did not eject", f)
			}
			if !all["conformance_"+f] {
				t.Errorf("full plan is missing conformance_%s", f)
			}
		}
	}

	off := base
	off.withConformance = false
	for name := range names(off) {
		if strings.HasPrefix(name, "conformance_") {
			t.Errorf("-with-conformance-tests=false still emitted %s", name)
		}
	}
}

// TestUnknownSourcesDetectsAStaleBinary checks the skew guard in both directions.
//
// The tier lists are compiled into this binary while their contents are read from
// the source tree at run time, so a binary older than its tree silently drops
// whatever was added since — an eject that builds and is merely missing a tier. The
// upstream tree must therefore be fully accounted for, and a file no list names must
// be reported.
func TestUnknownSourcesDetectsAStaleBinary(t *testing.T) {
	src, err := cleanDir("../..")
	if err != nil {
		t.Fatal(err)
	}
	if got := unknownSources(src); len(got) != 0 {
		t.Errorf("upstream tree has files no tier ejects: %v\n"+
			"either add them to a tier list or, if they are deliberately not ejected, "+
			"this guard needs to learn about them", got)
	}

	// Positive control: the check must be capable of returning non-zero.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "loader_nodelete_openbsd.go"), []byte("package ffi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ffi.go"), []byte("package ffi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := unknownSources(dir)
	if len(got) != 1 || got[0] != "loader_nodelete_openbsd.go" {
		t.Errorf("unknownSources = %v, want exactly [loader_nodelete_openbsd.go]", got)
	}
}
