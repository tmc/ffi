package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The inbound callback cost harness, which answers the question
// design-callbacks.md leaves open at Tier 2 (see the ffi-planning-documents
// branch): how much of a C->Go->C round
// trip is the reflection in callbackWrap, and how much is the transition it sits
// inside. Tier 2 removes the first and cannot touch the second.
//
// HOW IT RUNS, because the shape is unusual. An ejected package lives in a
// throwaway module of its own, so its benchmarks cannot be Go benchmarks of this
// package: they have to be compiled inside that module. So this file is a driver,
// not a benchmark. It ejects the module once, builds the C library once, writes
// benchmark sources into it, runs `go test -bench` there as a subprocess, and
// parses the result. Everything expensive — cc, the eject, `go mod download` —
// happens outside every timed region, in this process; the only thing the inner
// benchmark's loop contains is the call under test. A harness that shelled out to
// cc inside b.Loop would report the C compiler's runtime.
//
// It is a Test rather than a Benchmark for the same reason: this function's own
// ns/op would be the cost of forking `go test`, which is meaningless. The real
// subbenchmarks, with real ns/op and allocs/op, are the ones written into the
// ejected module below. This one runs them and tabulates.
//
// It is gated on FFI_EJECT_CALLBACK_BENCH=1 because it takes minutes and the
// package suite is ~11s. Run it with:
//
//	FFI_EJECT_CALLBACK_BENCH=1 go test -run TestInboundCallbackCost -v ./cmd/ffi-eject
//
// MEASUREMENT NOTE: the reported number per case is the MINIMUM over -count
// samples, not the mean. This is deliberate and it is not cherry-picking.
// Contention from other processes can only make a sample slower, never faster, so
// on a shared machine the minimum is the least biased estimator of the cost, while
// the mean tracks the machine's load. On the development host the means carried
// ±100% and even ±463% variance and were unusable; the minima were stable and
// monotone in arity. The raw per-sample output is logged too, so the spread stays
// visible rather than being hidden by the summary.
//
// The minimum protects a single arm and not a comparison between arms. Arms run
// sequentially, so drifting host load shifts them by different amounts, and the
// eject-vs-purego ratio moved enough between two runs of this harness to invent a
// 29% regression that did not exist. Treat any cross-arm difference smaller than
// the run-to-run spread as noise, and re-run before acting on one.

// benchApplyC is the C side of the measurement: three functions that call a
// callback at three arities, and three of exactly the same shape that do not.
//
// The noop* half is what makes the subtraction possible. It takes the same
// function-pointer argument in the same register and the same integer arguments,
// so a Go->C call to noopN sets up an identical outbound transition and then
// returns without ever entering Go. applyN minus noopN is the inbound half with
// the outbound half cancelled out.
const benchApplyC = `int apply1(int (*f)(int), int a) { return f(a); }
int apply3(int (*f)(int,int,int), int a, int b, int c) { return f(a,b,c); }
int apply6(int (*f)(int,int,int,int,int,int), int a, int b, int c, int d, int e, int g) { return f(a,b,c,d,e,g); }
int noop1(int (*f)(int), int a) { (void)f; return a + 1; }
int noop3(int (*f)(int,int,int), int a, int b, int c) { (void)f; return a + b + c; }
int noop6(int (*f)(int,int,int,int,int,int), int a, int b, int c, int d, int e, int g) { (void)f; return a+b+c+d+e+g; }
`

// benchRoundTripSrc is the end-to-end benchmark, written into the ejected
// module's root. Three arms per arity:
//
//   - eject:    a callback registered through the ejected NewCallback
//   - purego:   the same closure registered through stock purego.NewCallback
//   - outbound: the ejected callback address passed to a C function that
//     ignores it, so only the Go->C direction is exercised
//
// Every arm makes its outbound call through the SAME ejected wrapper (Call2 /
// Call4 / Call7). That is what makes eject-vs-purego a measurement of the two
// NewCallback implementations rather than of two different call paths, and it is
// what makes the outbound arm subtractable from the other two.
//
// The %[1]s verb is the module name; %[2]s is the purego import, dropped in the
// CGO_ENABLED=0 build where stock purego's own fakecgo cannot coexist with the
// ejected one.
const benchRoundTripSrc = `package main

import (
	"testing"

	fork "example.com/%[1]s/internal/ffi"
%[2]s)

var applyFn, noopFn [7]uintptr

func init() {
	h, err := fork.Open("./libapply.dylib")
	if err != nil {
		panic(err)
	}
	for _, n := range []string{"1", "3", "6"} {
		i := int(n[0] - '0')
		if applyFn[i], err = fork.Sym(h, "apply"+n); err != nil {
			panic(err)
		}
		if noopFn[i], err = fork.Sym(h, "noop"+n); err != nil {
			panic(err)
		}
	}
}

// The callback bodies are trivial arithmetic, so what is measured is the bridge
// and not the Go function on the far side of it.
func fn1() any { return func(a int32) int32 { return a + 1 } }
func fn3() any { return func(a, b, c int32) int32 { return a + b + c } }
func fn6() any {
	return func(a, b, c, d, e, f int32) int32 { return a + b + c + d + e + f }
}

var arities = []struct {
	name string
	n    int
	fn   func() any
}{{"1", 1, fn1}, {"3", 3, fn3}, {"6", 6, fn6}}

// call invokes applyN or noopN through the ejected typed wrappers. The wrapper
// arity is the C function's, which is the callback's plus the function pointer.
func call(target uintptr, n int, cb uintptr) uintptr {
	switch n {
	case 1:
		return fork.Call2(target, cb, 1)
	case 3:
		return fork.Call4(target, cb, 1, 2, 3)
	default:
		return fork.Call7(target, cb, 1, 2, 3, 4, 5, 6)
	}
}

func BenchmarkInbound(b *testing.B) {
	for _, a := range arities {
		ejectCB := fork.NewCallback(a.fn())
		arms := []struct {
			name   string
			target uintptr
			cb     uintptr
		}{
			{"eject", applyFn[a.n], ejectCB},
			{"outbound", noopFn[a.n], ejectCB},
		}
%[3]s
		for _, arm := range arms {
			b.Run(arm.name+"/arity"+a.name, func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					call(arm.target, a.n, arm.cb)
				}
			})
		}
	}
}
`

// benchPuregoArm is spliced into benchRoundTripSrc only in the CGO_ENABLED=1
// build. Stock purego brings its own fakecgo, which cannot coexist with the
// ejected one in a cgo=0 binary — the constraint
// TestFakecgoCannotCoexistWithPurego pins from the other direction.
const benchPuregoArm = `		arms = append(arms, struct {
			name   string
			target uintptr
			cb     uintptr
		}{"purego", applyFn[a.n], purego.NewCallback(a.fn())})
`

// benchWrapSrc is written into the ejected package itself rather than beside it,
// because it calls callbackWrap directly and that is unexported.
//
// This is the number the whole exercise turns on. It runs the reflective dispatch
// with no C anywhere: no trampoline, no crosscall2, just callbackWrap over a
// synthetic argument frame. It is therefore an upper bound on what a typed shim
// could remove, and comparing it against the end-to-end arm decomposes the round
// trip. That the allocation counts here match the end-to-end ones exactly is the
// cross-check that callbackWrap is in fact the whole allocating part of the
// inbound path.
const benchWrapSrc = `package ffi

import (
	"testing"
	"unsafe"
)

func BenchmarkCallbackWrap(b *testing.B) {
	for _, tc := range []struct {
		name string
		fn   any
	}{
		{"arity1", func(a int32) int32 { return a + 1 }},
		{"arity3", func(a, x, c int32) int32 { return a + x + c }},
		{"arity6", func(a, x, c, d, e, f int32) int32 { return a + x + c + d + e + f }},
	} {
		compileCallback(tc.fn)
		// The frame stands in for the register-and-stack block the trampoline
		// saves. Its contents do not matter, only that every slot the dispatch
		// reads is mapped.
		var frame [64]uintptr
		for i := range frame {
			frame[i] = uintptr(i + 1)
		}
		a := &callbackArgs{index: uintptr(cbs.numFn - 1), args: unsafe.Pointer(&frame[0])}
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				callbackWrap(a)
			}
		})
	}
}
`

// TestInboundCallbackCost measures the inbound path and reports the table Tier 2
// is to be decided on.
func TestInboundCallbackCost(t *testing.T) {
	if os.Getenv("FFI_EJECT_CALLBACK_BENCH") == "" {
		t.Skip("set FFI_EJECT_CALLBACK_BENCH=1 to run the inbound callback cost harness (minutes)")
	}
	skipUnlessCallbacksRunnable(t)

	// Many short samples rather than few long ones: on a contended machine the
	// minimum converges with sample count, not with sample duration.
	const benchtime, count = "50ms", "60"

	type run struct {
		name string
		cgo  string
		dir  string
		pkg  string
	}
	var runs []run

	// CGO_ENABLED=1: crosscall2 from the toolchain's runtime/cgo, all three arms.
	cgo1 := newCallbackModuleC(t, "cbbench1", defaultMaxCallbacks, false, benchApplyC)
	writeBenchModule(t, cgo1, "cbbench1", true)
	runs = append(runs,
		run{"cgo1", "1", cgo1, "."},
		run{"cgo1", "1", filepath.Join(cgo1, "internal", "ffi"), "."},
	)

	// CGO_ENABLED=0: crosscall2 from the vendored fakecgo. A different bootstrap,
	// so it is measured rather than assumed to match.
	cgo0 := newCallbackModuleC(t, "cbbench0", defaultMaxCallbacks, true, benchApplyC)
	writeBenchModule(t, cgo0, "cbbench0", false)
	runs = append(runs, run{"cgo0", "0", cgo0, "."})

	best := map[string]float64{}
	allocs := map[string]float64{}
	for _, r := range runs {
		cmd := exec.Command("go", "test", "-mod=mod", "-run", "XXX",
			"-bench", ".", "-benchtime", benchtime, "-count", count, r.pkg)
		cmd.Dir = r.dir
		cmd.Env = append(os.Environ(), "CGO_ENABLED="+r.cgo)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("CGO_ENABLED=%s: inner benchmark in %s: %v\n%s", r.cgo, r.dir, err, out)
		}
		t.Logf("=== raw samples, CGO_ENABLED=%s, %s ===\n%s", r.cgo, r.dir, out)
		parseBenchMin(t, r.name, string(out), best, allocs)
	}

	keys := make([]string, 0, len(best))
	for k := range best {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "\ninbound callback cost (minimum of %s samples of %s each)\n", count, benchtime)
	fmt.Fprintf(&b, "%-46s %10s %8s\n", "case", "ns/op", "allocs")
	for _, k := range keys {
		fmt.Fprintf(&b, "%-46s %10.1f %8.0f\n", k, best[k], allocs[k])
	}
	t.Log(b.String())
}

// writeBenchModule writes the two benchmark sources into an already-ejected
// module: the end-to-end one beside the package, and the callbackWrap one inside
// it. withPurego splices in the stock-purego arm, which only the cgo=1 build can
// carry.
//
// A main.go is written because the module root is package main; go test does not
// need a main function, but go vet and any stray build of the directory do.
func writeBenchModule(t testing.TB, dir, name string, withPurego bool) {
	t.Helper()
	imp, arm := "", ""
	if withPurego {
		imp, arm = "\n\t\"github.com/ebitengine/purego\"\n", benchPuregoArm
	}
	writeFile(t, filepath.Join(dir, "main.go"), "package main\n\nfunc main() {}\n")
	writeFile(t, filepath.Join(dir, "bench_test.go"),
		fmt.Sprintf(benchRoundTripSrc, name, imp, arm))
	writeFile(t, filepath.Join(dir, "internal", "ffi", "bench_wrap_test.go"), benchWrapSrc)
}

// parseBenchMin folds `go test -bench` output into the per-case minimum ns/op.
//
// The minimum, not the mean: see the measurement note at the top of this file.
// allocs/op is recorded as-is, because it does not vary between samples — and if
// it ever does, that is a finding rather than something to average away.
func parseBenchMin(t testing.TB, prefix, out string, best, allocs map[string]float64) {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || !strings.HasPrefix(fields[0], "Benchmark") {
			continue
		}
		ns, err := strconv.ParseFloat(fields[2], 64)
		if err != nil || fields[3] != "ns/op" {
			continue
		}
		// Trim the -GOMAXPROCS suffix go test appends, if it is there.
		id := fields[0]
		if i := strings.LastIndex(id, "-"); i > 0 {
			id = id[:i]
		}
		name := prefix + "/" + strings.TrimPrefix(id, "Benchmark")
		if cur, ok := best[name]; !ok || ns < cur {
			best[name] = ns
		}
		for i, f := range fields {
			if f == "allocs/op" && i > 0 {
				if v, err := strconv.ParseFloat(fields[i-1], 64); err == nil {
					allocs[name] = v
				}
			}
		}
	}
}
