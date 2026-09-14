package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestCallbackTableShapePerArch pins the two dispatch tables apart.
//
// They are not two spellings of one thing. arm64 puts the callback index in R12
// and branches; amd64 emits a bare CALL and recovers the index from the return
// address, so it has no index register at all. A generator written to the arm64
// shape assembles cleanly on amd64 and then dispatches every callback to the
// wrong Go function — silently, since every entry is still a valid instruction.
// Nothing downstream catches that, so it is checked here.
func TestCallbackTableShapePerArch(t *testing.T) {
	const n = 4
	for _, tc := range []struct {
		arch string
		// per is the lines one entry occupies, and want is the entry's text.
		per  int
		want []string
		// absent is text that belongs to the OTHER architecture's shape.
		absent string
	}{
		{arch: "amd64", per: 1, want: []string{"CALL callbackasm1(SB)"}, absent: "R12"},
		{arch: "arm64", per: 2, want: []string{"MOVD $%d, R12", "B    callbackasm1(SB)"}, absent: "CALL"},
	} {
		t.Run(tc.arch, func(t *testing.T) {
			src, err := emitCallbackTable(tc.arch, n)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(src, tc.absent) {
				t.Errorf("%s table contains %q, which belongs to the other architecture's shape:\n%s",
					tc.arch, tc.absent, src)
			}
			body := src[strings.Index(src, "TEXT callbackasm(SB)"):]
			lines := strings.Split(strings.TrimSpace(body), "\n")[1:] // drop the TEXT line
			if len(lines) != n*tc.per {
				t.Fatalf("%s table has %d entry lines, want %d entries of %d", tc.arch, len(lines), n, tc.per)
			}
			for i := range n {
				for j, want := range tc.want {
					if strings.Contains(want, "%d") {
						want = fmt.Sprintf(want, i)
					}
					if got := strings.TrimSpace(lines[i*tc.per+j]); got != want {
						t.Errorf("%s entry %d line %d = %q, want %q", tc.arch, i, j, got, want)
					}
				}
			}
		})
	}
}

// TestCallbackEntrySizeIsShared checks the one number the whole mechanism turns
// on reaches every place that has to agree with it.
//
// The stride appears three times: in the table this tool generates, in the
// callbackasmAddr it emits (which computes the address C is handed), and in
// purego's own callbackasm1 on amd64, which divides the return-address delta by
// it. Two of the three agreeing is not enough — a disagreement produces working
// builds that call the wrong function.
func TestCallbackEntrySizeIsShared(t *testing.T) {
	goHalf := emitCallbacks("ffi", defaultMaxCallbacks)
	for arch, size := range callbackEntrySize {
		if want := fmt.Sprintf("entrySize = %d", size); !strings.Contains(goHalf, want) {
			t.Errorf("emitted callbackasmAddr does not use %q for %s:\n%s", want, arch, goHalf)
		}
	}
}

// TestMaxCallbacksSizesTheTable checks -max-callbacks reaches both the generated
// table and the registry that indexes into it. A registry larger than the table
// hands out addresses past its end.
func TestMaxCallbacksSizesTheTable(t *testing.T) {
	const n = 7
	src, err := emitCallbackTable("arm64", n)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(src, "B    callbackasm1(SB)"); got != n {
		t.Errorf("table has %d entries, want %d", got, n)
	}
	if want := fmt.Sprintf("maxCallbacks = %d", n); !strings.Contains(emitCallbacks("ffi", n), want) {
		t.Errorf("the Go half does not bound the registry at %d", n)
	}
	if _, err := emitCallbackTable("arm64", 0); err == nil {
		t.Error("a zero-entry table was generated; its NewCallback could only panic")
	}
}

// TestCallbacksPlannedForEveryTarget is the guard for the per-architecture split.
//
// callbackasm1 arrives from a different upstream file per architecture: on amd64
// by widening the slice that used to cut it out of sys_amd64.s, on arm64 by
// vendoring sys_unix_arm64.s, which the inline plan does not otherwise name at
// all. sys_arm64.s contains no callbackasm whatsoever, so a fix that only widened
// the slice passes on amd64 and emits nothing on arm64. Both targets are checked
// because only checking one is exactly the mistake.
func TestCallbacksPlannedForEveryTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	mod := newPatchModule(t)

	for _, target := range []string{"darwin/amd64", "darwin/arm64"} {
		t.Run(strings.ReplaceAll(target, "/", "_"), func(t *testing.T) {
			o := patchOptions(t, mod, "")
			o.out = filepath.Join(t.TempDir(), "ffi")
			o.targets = target
			o.withCallbacks = true
			o.maxCallbacks = 4
			if err := run(o); err != nil {
				t.Fatalf("eject: %v", err)
			}

			if !anyFileContains(t, o.out, ".s", "TEXT "+o.prefix+"callbackasm1(SB)") {
				t.Errorf("%s eject has no callbackasm1; C would enter the dispatch table and jump nowhere", target)
			}
			if !anyFileContains(t, o.out, ".s", "TEXT "+o.prefix+"callbackasm(SB)") {
				t.Errorf("%s eject has no callbackasm dispatch table", target)
			}
			for _, want := range []string{"vendor_callbacks.go", "vendor_callbacks_guard_test.go"} {
				if _, err := os.Stat(filepath.Join(o.out, want)); err != nil {
					t.Errorf("%s eject is missing %s: %v", target, want, err)
				}
			}
		})
	}
}

// TestCallbackAmd64DivisorMatchesTheTable checks the third holder of the entry
// stride: purego's own callbackasm1, which on amd64 recovers the callback index
// by dividing the return-address delta by a hardcoded constant. That constant
// lives in vendored upstream assembly this tool does not write, so a purego bump
// that changed it would leave the generated table and the code reading it
// disagreeing, with no build failure.
func TestCallbackAmd64DivisorMatchesTheTable(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	mod := newPatchModule(t)

	o := patchOptions(t, mod, "")
	o.out = filepath.Join(t.TempDir(), "ffi")
	o.targets = "darwin/amd64"
	o.withCallbacks = true
	o.maxCallbacks = 4
	if err := run(o); err != nil {
		t.Fatalf("eject: %v", err)
	}
	want := fmt.Sprintf("MOVQ $%d, CX", callbackEntrySize["amd64"])
	if !anyFileContains(t, o.out, ".s", want) {
		t.Errorf("no vendored assembly divides by the %d-byte entry stride (%q); purego's index recovery "+
			"no longer matches the generated table", callbackEntrySize["amd64"], want)
	}
}

// TestCallbackPrefixingLeavesCrosscall2Alone is the inverse of
// assertPrefixedDynamicImport: that one checks a real C symbol is NOT renamed
// while its local alias is, this one checks the symbols the ejected package owns
// ARE renamed while the one it does not own is left alone.
//
// crosscall2 is that symbol. The callback trampoline calls it to re-enter Go, and
// it is supplied from outside under that exact name — by runtime/cgo under
// CGO_ENABLED=1 and by fakecgo under 0. Prefixing it does not relocate it, it
// disconnects it, and it breaks both cgo modes at once.
func TestCallbackPrefixingLeavesCrosscall2Alone(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	mod := newPatchModule(t)

	o := patchOptions(t, mod, "")
	o.out = filepath.Join(t.TempDir(), "ffi")
	o.targets = "darwin/arm64"
	o.withCallbacks = true
	o.maxCallbacks = 4
	if err := run(o); err != nil {
		t.Fatalf("eject: %v", err)
	}

	asm := readFileString(t, filepath.Join(o.out, "vendor_sys_unix_arm64.s"))
	if !strings.Contains(asm, "TEXT "+o.prefix+"callbackasm1(SB)") {
		t.Errorf("callbackasm1 was not prefixed; it would collide with stock purego's:\n%s", asm)
	}
	if strings.Contains(asm, o.prefix+"crosscall2") {
		t.Fatal("crosscall2 was prefixed; runtime/cgo and fakecgo both supply it under that exact name, " +
			"so the renamed call resolves to nothing")
	}
	if !strings.Contains(asm, "BL crosscall2(SB)") {
		t.Errorf("the callback trampoline no longer calls crosscall2:\n%s", asm)
	}

	table := readFileString(t, filepath.Join(o.out, "vendor_zcallback_arm64.s"))
	if !strings.Contains(table, "TEXT "+o.prefix+"callbackasm(SB)") {
		t.Error("the dispatch table's TEXT line was not prefixed")
	}
	if !strings.Contains(table, "B    "+o.prefix+"callbackasm1(SB)") {
		t.Error("the dispatch table's branch operand was not prefixed; it would branch into stock purego")
	}

	// The Go half's linkname names the same assembly symbol, and the two are
	// rewritten by one pass. A mismatch is an undefined-symbol link error, which
	// is loud — but the point of the flag is that it works, not that it fails
	// clearly.
	goHalf := readFileString(t, filepath.Join(o.out, "vendor_callbacks.go"))
	if !strings.Contains(goHalf, "//go:linkname __callbackasm "+o.prefix+"callbackasm\n") {
		t.Errorf("the linkname target was not prefixed in lockstep with the table's TEXT line:\n%s", goHalf)
	}
}

// TestCallbacksRejectedInLinknameMode checks the flag is refused where it would
// vendor assembly the mode exists to avoid — and where purego.NewCallback is
// already available.
func TestCallbacksRejectedInLinknameMode(t *testing.T) {
	o := options{mode: "linkname", out: t.TempDir(), withCallbacks: true, maxCallbacks: defaultMaxCallbacks}
	err := o.validate()
	if err == nil {
		t.Fatal("-with-callbacks was accepted in linkname mode")
	}
	if !strings.Contains(err.Error(), "-with-callbacks") {
		t.Errorf("error does not name the flag: %v", err)
	}
}

// TestCallbacksAreOptIn pins the default: an inline eject without the flag emits
// neither the callback assembly nor the Go half, so a consumer that never calls
// back into Go carries none of it.
func TestCallbacksAreOptIn(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	mod := newPatchModule(t)

	o := patchOptions(t, mod, "")
	o.out = filepath.Join(t.TempDir(), "ffi")
	o.targets = "darwin/arm64"
	if err := run(o); err != nil {
		t.Fatalf("eject: %v", err)
	}
	if _, err := os.Stat(filepath.Join(o.out, "vendor_callbacks.go")); err == nil {
		t.Error("an eject without -with-callbacks emitted the Go callback half")
	}
	if anyFileContains(t, o.out, ".s", "callbackasm") {
		t.Error("an eject without -with-callbacks vendored callback assembly")
	}
}

// The tests above this line are plan-shape: they assert which files an eject
// wrote and what text is in them. Not one of them proves a callback works.
//
// Everything below is run-shape. It is the only
// shape that catches this class of bug, because every interesting failure mode of
// the callback path assembles cleanly and links: a wrong entry stride dispatches
// to the wrong Go function, a wrong callbackArgs offset writes the return value
// through whatever now sits at that offset. Both produce a green plan suite.
//
// HOST COVERAGE, STATED PLAINLY: these run on the host and nothing else, so on a
// darwin/arm64 machine they exercise the arm64 dispatch shape ONLY — MOVD of the
// index into R12, then a branch. The amd64 shape is genuinely different (a bare
// CALL, index recovered from the return address by a 5-byte stride) and is NOT
// executed here by anything. TestCallbackTableShapePerArch and
// TestCallbackAmd64DivisorMatchesTheTable are what amd64 has, and they are static
// checks. Running these under GOARCH=amd64 on this host is not an option either:
// callbacks re-enter Go through crosscall2 in a real process, so it needs a real
// amd64 machine or emulation, not a cross build.

// callbackApplyC is the C side of the round trip: a function that takes a
// function pointer and calls it. Deliberately trivial, so a failure is about the
// bridge rather than about the C.
const callbackApplyC = "int apply(int (*f)(int), int x) { return f(x); }\n"

// newCallbackModule ejects an inline package with -with-callbacks into a
// throwaway module, builds libapply beside it, and returns the module directory.
// The caller writes main.go and runs it.
//
// maxCB sizes the generated dispatch table. withFakecgo decides which crosscall2
// the trampoline re-enters Go through: the toolchain's runtime/cgo under
// CGO_ENABLED=1, the vendored bootstrap under 0.
//
// The C source is written outside the module. A .c file in a package directory is
// a build error under CGO_ENABLED=0 ("C source files not allowed when not using
// cgo"), and the cgo=0 half of these tests is the half that most needs to run.
func newCallbackModule(t *testing.T, name string, maxCB int, withFakecgo bool) string {
	t.Helper()
	return newCallbackModuleC(t, name, maxCB, withFakecgo, callbackApplyC)
}

// newCallbackModuleC is newCallbackModule with the C source as a parameter and a
// testing.TB receiver, so the benchmark harness in callbacks_bench_test.go can
// build a different library into the same module shape.
func newCallbackModuleC(t testing.TB, name string, maxCB int, withFakecgo bool, csrcText string) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"),
		"module example.com/"+name+"\n\ngo 1.23\n\nrequire github.com/ebitengine/purego "+patchTestPuregoVersion+"\n")
	dl := exec.Command("go", "mod", "download", puregoPath)
	dl.Dir = dir
	if out, err := dl.CombinedOutput(); err != nil {
		t.Fatalf("go mod download: %v\n%s", err, out)
	}

	csrc := filepath.Join(t.TempDir(), "apply.c")
	writeFile(t, csrc, csrcText)
	lib := filepath.Join(dir, "libapply.dylib")
	ccArgs := []string{"-shared", "-fPIC", "-o", lib, csrc}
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

	o := options{
		src:           repoRoot(t),
		mod:           dir,
		out:           filepath.Join(dir, "internal", "ffi"),
		pkg:           "ffi",
		mode:          "inline",
		prefix:        "cbrun_",
		targets:       runtime.GOOS + "/" + runtime.GOARCH,
		puregoVersion: patchTestPuregoVersion,
		withCallbacks: true,
		maxCallbacks:  maxCB,
		withFakecgo:   withFakecgo,
		withWrappers:  true, // the programs below call C through Call2
	}
	if err := run(o); err != nil {
		t.Fatalf("eject: %v", err)
	}
	return dir
}

// runCallbackMain writes main.go into dir and go-runs it under the given
// CGO_ENABLED, returning the combined output. A non-zero exit fails the test:
// these programs report by printing, so a panic is always a real failure.
func runCallbackMain(t *testing.T, dir, cgo, src string) string {
	t.Helper()
	writeFile(t, filepath.Join(dir, "main.go"), src)
	cmd := exec.Command("go", "run", "-mod=mod", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED="+cgo)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("CGO_ENABLED=%s: go run: %v\n%s", cgo, err, out)
	}
	return string(out)
}

// skipUnlessCallbacksRunnable gates the run tests on a host that can execute
// them: darwin, where inline mode is proven, with a C compiler for the library
// the callback is handed to.
func skipUnlessCallbacksRunnable(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("ejects, builds and runs a module")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("inline mode is proven and gated on darwin")
	}
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("cc not found")
	}
}

// callbackRoundTripMain registers one Go function, hands its address to C, and
// has C call it back with several values. Several rather than one because a
// single value cannot distinguish a working argument path from a callback that
// ignores its argument and returns a constant that happens to match.
const callbackRoundTripMain = `package main

import (
	"fmt"

	fork "example.com/%s/internal/ffi"
)

func main() {
	h, err := fork.Open("./libapply.dylib")
	if err != nil {
		panic(err)
	}
	apply, err := fork.Sym(h, "apply")
	if err != nil {
		panic(err)
	}
	// 3x+1 is not idempotent, not the identity, and distinguishes sign, so a
	// truncated or sign-extended argument shows up in the result.
	cb := fork.NewCallback(func(x int32) int32 { return x*3 + 1 })
	for _, x := range []int32{0, 1, 7, -5, 1000} {
		got := int32(fork.Call2(apply, cb, uintptr(uint32(x))))
		fmt.Printf("apply(%%d)=%%d want=%%d\n", x, got, x*3+1)
	}
	fmt.Println("ok")
}
`

// TestCallbackRoundTripRuns is the essential test: C calls a Go function through
// the ejected callback path and the value comes back.
//
// Both CGO_ENABLED settings, as subtests, because they are different bootstraps
// and not a formality. The trampoline re-enters Go through crosscall2, supplied
// by runtime/cgo at 1 and by the vendored fakecgo at 0; a callback path that
// works under one can be broken under the other. That is why the cgo=0 module is
// ejected with -with-fakecgo.
func TestCallbackRoundTripRuns(t *testing.T) {
	skipUnlessCallbacksRunnable(t)

	for _, cgo := range []string{"0", "1"} {
		t.Run("cgo"+cgo, func(t *testing.T) {
			name := "cbroundtrip" + cgo
			// -with-fakecgo only in the cgo=0 build. Under 1 it would collide with
			// the toolchain's real cgo, which is the constraint
			// TestFakecgoCannotCoexistWithPurego pins from the other direction.
			dir := newCallbackModule(t, name, defaultMaxCallbacks, cgo == "0")
			out := runCallbackMain(t, dir, cgo, fmt.Sprintf(callbackRoundTripMain, name))
			for _, x := range []int32{0, 1, 7, -5, 1000} {
				want := fmt.Sprintf("apply(%d)=%d want=%d", x, x*3+1, x*3+1)
				if !strings.Contains(out, want) {
					t.Errorf("CGO_ENABLED=%s: missing %q in:\n%s", cgo, want, out)
				}
			}
		})
	}
}

// TestCallbacksNeedACgoBootstrap asserts the gate on the configuration that has
// no crosscall2 at all: CGO_ENABLED=0 without -with-fakecgo.
//
// This is a negative test, so it matches on what actually goes wrong rather than
// on err != nil, which would keep passing after the gate stopped holding. What
// goes wrong is a LINK failure — the vendored callbackasm1 has a relocation to
// crosscall2 and nothing defines it — which is earlier and louder than the
// vendor_cgo0_stub.go init panic that gates the calls path. The stub is still
// emitted here; the linker simply gets there first.
func TestCallbacksNeedACgoBootstrap(t *testing.T) {
	skipUnlessCallbacksRunnable(t)

	dir := newCallbackModule(t, "cbnobootstrap", defaultMaxCallbacks, false)
	writeFile(t, filepath.Join(dir, "main.go"), fmt.Sprintf(callbackRoundTripMain, "cbnobootstrap"))

	cmd := exec.Command("go", "build", "-mod=mod", "-o", filepath.Join(t.TempDir(), "nobootstrap"), ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("a -with-callbacks package built under CGO_ENABLED=0 without -with-fakecgo; " +
			"the trampoline would enter a crosscall2 that does not exist")
	}
	if got := string(out); !strings.Contains(got, "crosscall2") {
		t.Fatalf("build failed for some reason other than the missing crosscall2, so this test "+
			"no longer checks the gate: %v\n%s", err, out)
	}
}

// callbackTableEdgeMain registers exactly maxCallbacks callbacks, invokes every
// one, and then registers one more.
//
// The last slot is the point. An off-by-one in the generated table — n-1 entries
// emitted, or an address computed one entry past the end — is invisible until the
// final index is actually used, and every test that registers a handful of
// callbacks uses only the first few.
const callbackTableEdgeMain = `package main

import (
	"fmt"

	fork "example.com/%s/internal/ffi"
)

const maxCB = %d

func main() {
	h, err := fork.Open("./libapply.dylib")
	if err != nil {
		panic(err)
	}
	apply, err := fork.Sym(h, "apply")
	if err != nil {
		panic(err)
	}
	var cbs []uintptr
	for i := range maxCB {
		// Each callback returns a value derived from its own index, so a
		// dispatch to the wrong slot returns the wrong number rather than a
		// plausible one.
		base := int32(1000 + i)
		cbs = append(cbs, fork.NewCallback(func(x int32) int32 { return base + x }))
	}
	for i, cb := range cbs {
		fmt.Printf("slot%%d=%%d\n", i, int32(fork.Call2(apply, cb, uintptr(uint32(7)))))
	}

	// The registry is bounded by the table it indexes, so exhausting it must
	// panic rather than hand out an address past the table's end.
	defer func() {
		r := recover()
		if r == nil {
			fmt.Println("overflow=none")
			return
		}
		fmt.Printf("overflow=%%v\n", r)
	}()
	fork.NewCallback(func(x int32) int32 { return 0 })
}
`

// TestCallbackTableEdgeRuns runs the last slot of a deliberately small table and
// then overflows it. Small so the last slot is cheap to reach; the sizing knob is
// -max-callbacks, and a table of 8 exercises the same arithmetic as one of 2000.
func TestCallbackTableEdgeRuns(t *testing.T) {
	skipUnlessCallbacksRunnable(t)

	const maxCB = 8
	dir := newCallbackModule(t, "cbtableedge", maxCB, false)
	out := runCallbackMain(t, dir, "1", fmt.Sprintf(callbackTableEdgeMain, "cbtableedge", maxCB))

	for i := range maxCB {
		want := fmt.Sprintf("slot%d=%d", i, 1000+i+7)
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "overflow=none") {
		t.Errorf("registering callback %d in a %d-entry table did not panic; the address handed to C "+
			"would be past the end of the dispatch table:\n%s", maxCB+1, maxCB, out)
	}
	// Naming the limit, not just panicking: purego's message is what a consumer
	// reads when it registers per closure instead of per signature.
	if !strings.Contains(out, "maximum number of callbacks") {
		t.Errorf("the overflow panic does not say what was exhausted:\n%s", out)
	}
}

// callbackDistinctMain registers several different Go functions and invokes each.
const callbackDistinctMain = `package main

import (
	"fmt"

	fork "example.com/%s/internal/ffi"
)

func main() {
	h, err := fork.Open("./libapply.dylib")
	if err != nil {
		panic(err)
	}
	apply, err := fork.Sym(h, "apply")
	if err != nil {
		panic(err)
	}
	// Distinct closed-over constants and distinct arithmetic, so no two agree on
	// any input: a swap between them is visible for every x, not just some.
	fns := []func(int32) int32{
		func(x int32) int32 { return x + 11 },
		func(x int32) int32 { return x*2 + 22 },
		func(x int32) int32 { return x*3 + 33 },
		func(x int32) int32 { return x*4 + 44 },
	}
	for i, f := range fns {
		cb := fork.NewCallback(f)
		fmt.Printf("fn%%d=%%d\n", i, int32(fork.Call2(apply, cb, uintptr(uint32(5)))))
	}
}
`

// TestMultipleCallbacksDispatchDistinctly is the test a wrong entry stride fails
// and a single-callback test does not.
//
// With a bad stride every index still lands inside the table, on an entry that
// assembles and branches to callbackasm1 — so registering one callback and
// calling it works fine, because index 0 is at offset 0 whatever the stride is.
// Only the second and later callbacks land on the wrong entry. Four functions,
// each returning something only it can return.
func TestMultipleCallbacksDispatchDistinctly(t *testing.T) {
	skipUnlessCallbacksRunnable(t)

	dir := newCallbackModule(t, "cbdistinct", defaultMaxCallbacks, false)
	out := runCallbackMain(t, dir, "1", fmt.Sprintf(callbackDistinctMain, "cbdistinct"))

	const x = 5
	for i, want := range []int32{x + 11, x*2 + 22, x*3 + 33, x*4 + 44} {
		line := fmt.Sprintf("fn%d=%d", i, want)
		if !strings.Contains(out, line) {
			t.Errorf("missing %q in:\n%s\ncallback %d dispatched to the wrong Go function, "+
				"which is what a wrong table entry stride looks like", line, out, i)
		}
	}
}

// anyFileContains reports whether any file in dir with the given extension
// contains want.
func anyFileContains(t *testing.T, dir, ext, want string) bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ext {
			continue
		}
		if strings.Contains(readFileString(t, filepath.Join(dir, e.Name())), want) {
			return true
		}
	}
	return false
}

func readFileString(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// callbackBadArgMain calls NewCallback with values that are not usable
// functions, recovering each panic so one program reports every case.
const callbackBadArgMain = `package main

import (
	"fmt"

	fork "example.com/%s/internal/ffi"
)

func try(name string, v any) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Printf("%%s=panic:%%v\n", name, r)
			return
		}
		fmt.Printf("%%s=accepted\n", name)
	}()
	fork.NewCallback(v)
}

func main() {
	try("untypednil", nil)
	try("nilfunc", (func(int32) int32)(nil))
	try("notfunc", 42)
	try("nilptr", (*int)(nil))
}
`

// TestNewCallbackRejectsNonFunctions checks the ejected NewCallback validates
// before it reflects over a signature.
//
// purego's own NewCallback ranges over NumIn first and reaches its Kind check
// only inside compileCallback, so a non-func panics with a reflect-internal
// message and an untyped nil dereferences a nil Type (ebitengine/purego#507).
// The ejected copy is ffi-eject's own source rather than vendored assembly, so
// the ordering is fixed here rather than waited on upstream. What this test pins
// is the message a consumer sees: naming the package and the mistake, not
// "reflect: NumIn of non-func type".
func TestNewCallbackRejectsNonFunctions(t *testing.T) {
	skipUnlessCallbacksRunnable(t)

	dir := newCallbackModule(t, "cbbadarg", defaultMaxCallbacks, false)
	out := runCallbackMain(t, dir, "1", fmt.Sprintf(callbackBadArgMain, "cbbadarg"))

	for _, c := range []struct{ name, want string }{
		{"untypednil", "ffi: the type must be a function but was not"},
		{"nilfunc", "ffi: function must not be nil"},
		{"notfunc", "ffi: the type must be a function but was not"},
		{"nilptr", "ffi: the type must be a function but was not"},
	} {
		want := c.name + "=panic:" + c.want
		if !strings.Contains(out, want) {
			t.Errorf("NewCallback(%s): missing %q in:\n%s", c.name, want, out)
		}
	}
}
