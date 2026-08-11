// Package main implements ffivet, a go vet analyzer that flags Go pointers
// passed to github.com/tmc/ffi calls without being kept alive across the call.
//
// The ffi.Call* functions take C-pointer arguments as bare uintptr values. The
// garbage collector does not treat a uintptr as a reference, so a Go object whose
// only live reference is a uintptr(unsafe.Pointer(x)) argument can be moved or
// collected during the call, leaving the C function to dereference freed or
// relocated memory. The robust fix is a runtime.Pinner bracketing the call (Pin
// forces the object to the heap and pins it) or a //go:uintptrescapes wrapper;
// runtime.KeepAlive after the call prevents reclamation but NOT movement, so it
// is sufficient only for objects that are already heap-resident — a stack-
// resident object moves with its goroutine stack and the laundered word goes
// stale (see noescape_probe_test.go in the ffitest package). C-allocated memory
// needs no guard.
//
// This class of bug is invisible to the runtime, which is why a static analyzer
// is the only instrument available for it. The runtime's own check, cgocheck,
// inspects pointers crossing into non-Go code; by the time a value reaches the
// funnel it has been laundered through uintptr(unsafe.Pointer(x)) and there is no
// pointer left to inspect. GOEXPERIMENT=cgocheck2 does not help either, since its
// deeper checks live in the write barriers rather than at the call. So a clean
// cgocheck run says nothing about these call sites, and ffivet is not a
// convenience over a dynamic check — it is the substitute for one that cannot
// exist.
//
// Its limits follow from being a vet analyzer. ffivet reasons about one function
// body at a time, so a pointer laundered in one frame and passed through a slice,
// a helper, or a parameter into a call in another frame is outside what it can
// see. Silence about such a site is not a verdict; run -opaque-args to enumerate
// them.
//
// ffivet reports a Go pointer laundered into an ffi call when nothing keeps it
// alive after the call. Within a function it is order- and coverage-aware: a
// runtime.KeepAlive or runtime.Pinner.Pin counts only if it appears after the ffi
// call and, when the laundered value is a simple variable, names that same
// variable. It recognizes launderings written as uintptr(unsafe.Pointer(x)), as
// pointer arithmetic (unsafe.Add / unsafe.Slice over such a pointer), and through
// a named type whose underlying type is uintptr.
//
// A laundering is accepted — not flagged — when the call target itself pins and
// the conversion is written directly as an argument of the target call (see
// -target-pins), or when a runtime.Pinner brackets the call. A bare post-call
// runtime.KeepAlive does not discharge it: KeepAlive stops reclamation but not
// movement, so it is unsound for any buffer escape analysis leaves on the stack.
//
// A //go:uintptrescapes directive on the enclosing function discharges nothing:
// the directive acts at calls TO the marked function — the compiler pins a
// pointer converted to uintptr in the marked function's argument list at each
// caller — and has no effect on the calls the function itself makes, so a
// laundering inside its body needs a guard like any other.
//
// The direct-argument requirement mirrors the compiler exactly: the
// //go:uintptrescapes rewrite fires only on an argument that is syntactically an
// unsafe.Pointer-to-uintptr conversion. A pointer laundered to a uintptr local
// first, wrapped in arithmetic, or detoured through a named uintptr type arrives
// at the pinning target as a plain integer — nothing is pinned — so those shapes
// still require a caller-side guard even under -target-pins.
//
// A laundering covered only by KeepAlive is reported with a distinct message. The
// analyzer cannot see escape-analysis results, so this is deliberately over-broad:
// it also flags heap-resident buffers whose KeepAlive happens to be sufficient
// today. That is the correct trade. Whether a buffer lands on the stack is a
// compiler decision that can change under an unrelated edit, so a rule that
// depends on it is not one a caller can apply by reading their own code. The
// movement hazard is demonstrated by the ffitest package's noescape probe test: a
// stack copy relocates a KeepAlive-guarded buffer and the laundered word goes
// stale.
//
// -require-pinner=false restores the older permissive behavior, for consumers
// staging the conversion of existing call sites.
//
// The -pkg and -funcs flags retarget the check at an ejected copy of the funnel: a
// downstream package may vendor the Call/CallFloat funnel under its own import path
// and generate typed Call<N> wrappers over it. Point ffivet at that package with
// -pkg <path> -funcs Call1,Call2,... to lint those call sites with the same rules,
// rather than maintaining a forked analyzer. Set -target-pins when the configured
// entry points carry //go:uintptrescapes (the generated wrappers do; the bare
// ffi.Call/CallFloat funnel does not).
//
// -check-empty-slice adds a separate rule for a separate failure: &s[0] on a slice
// that reaches a call entry point with nothing to prove it is non-empty. The index
// panics before any Pin runs, so the liveness contract never comes into play, and a
// length of zero is often legal for the C function being called. A dominating check
// discharges it — an early return on len(s) == 0, an enclosing len(s) > 0 branch, a
// range over s — as does a defining expression that cannot be empty, a composite
// literal with elements or an append that adds one, provided nothing reassigns the
// variable in between. It is off by default; audit a consumer with it before turning
// it on in a gate.
//
// A //ffivet:ignore directive suppresses the diagnostics on its own line and the
// line after it, for the cases where a pointer's provenance is documented rather
// than derivable — a parameter a doc comment declares to be C-allocated reads to the
// analyzer like any other pointer. The directive must carry a reason:
//
//	u := uintptr(unsafe.Pointer(p)) //ffivet:ignore p is C-allocated, see Alloc's doc
//
// A bare directive suppresses nothing and is itself reported, because an unexplained
// suppression cannot be told from a forgotten one. The scope is two lines rather than
// a whole function so a waiver cannot silently cover findings nobody reviewed, and
// -report-ignored surfaces the suppressed diagnostics anyway, marked, so an audit can
// see every finding rather than only the unwaived ones.
//
// It is a lint, not a proof: it does not follow a pointer laundered through
// another function or stored on the heap, and when it cannot identify the laundered
// variable it falls back to accepting any post-call keep-alive. Treat a clean run
// as "no obvious violation," not "provably safe"; the liveness contract on ffi.Call
// still governs.
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

// defaultPkgPath and defaultFuncs target ffi's own Call/CallFloat entry points.
// The -pkg and -funcs flags retarget the same checks at an ejected copy of the
// funnel (e.g. a downstream mlxpurego.Call*), so the one analyzer lints both
// rather than a forked copy per consumer.
//
// -pkg is no longer required for that, though: a package that declares the funnel
// itself is detected by its signature and analyzed as its own target (see
// targetPath). Requiring the flag meant the default run over an ejected tree
// matched nothing and exited 0, which reads exactly like a clean report.
const defaultPkgPath = "github.com/tmc/ffi"
const defaultFuncs = "Call,CallFloat"

const diagMsg = "Go pointer passed to ffi call as uintptr without keeping it alive; " +
	"the GC may move or free it during the call — pin it with runtime.Pinner across " +
	"the call (or use C-allocated memory); runtime.KeepAlive after the call guards " +
	"liveness only, not movement"

const strictDiagMsg = "Go pointer discharged only by runtime.KeepAlive; use " +
	"runtime.Pinner, because KeepAlive guards liveness but not movement — a stack " +
	"copy relocates the buffer and the laundered word goes stale " +
	"(-require-pinner=false to accept KeepAlive during a migration)"

const emptySliceDiagMsg = "indexing element of Go slice without a dominating length check; " +
	"&s[...] panics on an empty slice — check len(s) > 0 or use unsafe.SliceData"

// opaqueDiagMsg states a limit rather than a defect. The value may be a laundered
// Go pointer or an ordinary handle; this analyzer is intraprocedural and cannot
// tell. Reporting it is the honest alternative to exiting 0 over a call path that
// was never examined.
const opaqueDiagMsg = "ffi call receives a uintptr whose provenance is not visible in " +
	"this frame (%s); ffivet is intraprocedural and cannot tell whether it is a " +
	"laundered Go pointer, so this call site is NOT covered — audit it by hand, or " +
	"launder in the same frame as the call so the check applies"

// opaquePointerDiagMsg covers an unsafe.Pointer argument, where the hazard is not
// laundering — the GC does trace an unsafe.Pointer, so the object stays live while
// the value sits in a Go frame. What is missing is a pin across the call, and any
// guarantee about what the callee does with the address afterwards. A callee that
// stores it holds memory Go has no reference to, which no post-call KeepAlive can
// fix: the pointer must stay reachable until the foreign side is done with it,
// which may be a callback rather than a return.
const opaquePointerDiagMsg = "ffi call receives an unsafe.Pointer whose provenance is " +
	"not visible in this frame (%s); the GC traces it but nothing pins it, so the " +
	"object may move during the call, and if the callee retains the address past the " +
	"call no Go reference remains — ffivet checks neither, so this call site is NOT " +
	"covered"

// pkgPath and funcNames hold the -pkg / -funcs flag values; singlechecker parses
// them before Run. funcNames is empty to mean "any exported Call*-prefixed name".
// targetPins declares that the configured entry points themselves carry
// //go:uintptrescapes (so they pin their own pointer arguments); it is false for
// ffi.Call/CallFloat, which do not pin and require the caller to keep alive.
// requirePinner rejects a bare runtime.KeepAlive as a discharge; it defaults on
// and -require-pinner=false restores the older permissive behavior.
var (
	pkgPath       = defaultPkgPath
	funcNames     = defaultFuncs
	targetPins    = false
	requirePinner = true
	checkEmpty    = false
	reportIgnored = false
	opaqueArgs    = false
)

// analyzer is the ffivet Analyzer.
var analyzer = &analysis.Analyzer{
	Name:     "ffivet",
	Doc:      "report Go pointers passed to ffi calls without being kept alive across the call",
	URL:      "https://pkg.go.dev/github.com/tmc/ffi/cmd/ffivet",
	Flags:    newFlags(),
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

// newFlags registers -pkg and -funcs on the analyzer's flag set.
func newFlags() flag.FlagSet {
	fs := flag.NewFlagSet("ffivet", flag.ExitOnError)
	fs.StringVar(&pkgPath, "pkg", defaultPkgPath,
		"import path of the package whose call entry points to check")
	fs.StringVar(&funcNames, "funcs", defaultFuncs,
		"comma-separated exact function names to treat as call entry points; "+
			"empty means any exported name starting with \"Call\"")
	fs.BoolVar(&targetPins, "target-pins", false,
		"treat the configured entry points as carrying //go:uintptrescapes (they pin "+
			"a pointer converted to uintptr directly in a call argument); set when "+
			"checking generated wrappers, leave off for the ffi.Call/CallFloat funnel")
	fs.BoolVar(&requirePinner, "require-pinner", true,
		"require runtime.Pinner, not a bare runtime.KeepAlive, to discharge a "+
			"laundering — KeepAlive guards liveness but not movement, so it is unsound "+
			"for a stack-resident buffer (a stack copy relocates it and the laundered "+
			"word goes stale); -require-pinner=false restores the older permissive "+
			"behavior for a staged migration")
	fs.BoolVar(&checkEmpty, "check-empty-slice", false,
		"check for slice element indexing (&s[0]) without a dominating length check")
	fs.BoolVar(&opaqueArgs, "opaque-args", false,
		"report ffi-call uintptr arguments whose provenance is not visible in the "+
			"calling frame — a slice element, a call result, or a parameter. The "+
			"analyzer is intraprocedural, so it cannot tell whether such a value is a "+
			"laundered Go pointer; without this flag those sites are silently "+
			"uncovered and the run exits 0 having checked none of them")
	fs.BoolVar(&reportIgnored, "report-ignored", false,
		"report diagnostics that //ffivet:ignore suppresses, marked as suppressed, so an "+
			"audit can see every finding rather than only the unwaived ones")
	return *fs
}

// targetFuncs returns the configured entry-point names as a set, or nil when the
// -funcs value is empty (meaning "any Call*-prefixed name").
func targetFuncs() map[string]bool {
	funcNames = strings.TrimSpace(funcNames)
	if funcNames == "" {
		return nil
	}
	set := map[string]bool{}
	for _, name := range strings.Split(funcNames, ",") {
		if name = strings.TrimSpace(name); name != "" {
			set[name] = true
		}
	}
	return set
}

// launderSite is a place a Go pointer is converted to a uintptr (or a value
// derived from one) that may flow into an ffi call.
type launderSite struct {
	pos  token.Pos
	conv *ast.CallExpr // the uintptr conversion expression itself
	root *types.Var    // the Go variable being laundered, or nil if not a simple ident
}

// guardSite is a runtime.KeepAlive or runtime.Pinner.Pin call.
type guardSite struct {
	pos      token.Pos
	covers   *types.Var // the variable it keeps alive, or nil if not a simple ident
	pin      bool       // true for a Pinner.Pin: movement-sound, satisfies -require-pinner
	anyMode  bool       // true for a guard whose argument we could not resolve
	anyOrder bool       // true when the guard's effect is not tied to its source position:
	//                     a Pinner.Pin brackets the call, and a deferred KeepAlive runs at
	//                     function return — both protect a call regardless of where they
	//                     appear in source.
}

func run(pass *analysis.Pass) (any, error) {
	target, ok := targetPath(pass)
	if !ok {
		return nil, nil // package does not use the target funnel; nothing to check
	}
	insp := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	funcs := targetFuncs()
	ig := collectIgnores(pass)

	// Build a map from each nested FuncLit to its enclosing FuncDecl.Body.
	// FuncLits not inside any FuncDecl (package-level var initializers) are
	// absent from the map and default to their own body below.
	enclosing := make(map[*ast.FuncLit]*ast.BlockStmt)
	insp.Preorder([]ast.Node{(*ast.FuncDecl)(nil)}, func(n ast.Node) {
		fnDecl := n.(*ast.FuncDecl)
		if fnDecl.Body == nil {
			return
		}
		ast.Inspect(fnDecl.Body, func(node ast.Node) bool {
			if lit, ok := node.(*ast.FuncLit); ok {
				enclosing[lit] = fnDecl.Body
			}
			return true
		})
	})

	insp.Preorder([]ast.Node{(*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)}, func(n ast.Node) {
		var body, encBody *ast.BlockStmt
		switch fn := n.(type) {
		case *ast.FuncDecl:
			body = fn.Body
			encBody = fn.Body
		case *ast.FuncLit:
			body = fn.Body
			if outer, ok := enclosing[fn]; ok {
				encBody = outer
			} else {
				encBody = fn.Body // package-level literal; its own body is the root
			}
		}
		if body != nil {
			checkFunc(pass, ig, body, encBody, funcs, target)
		}
	})
	return nil, nil
}

// targetPath returns the import path to treat as the call funnel for this package,
// and whether the package uses one at all.
//
// The -pkg default is github.com/tmc/ffi, which is right when the funnel is imported
// but never matches an ejected copy: that copy lives at the consumer's own import
// path, which upstream cannot know. Matching on path alone therefore skipped every
// package in an ejected tree and exited 0 having examined nothing — a safety tool
// reporting clean because it never looked.
//
// So a package that declares the funnel itself is its own target, identified by the
// shape of the declaration rather than by its path. That is the one property an
// eject preserves: ffi-eject copies call_funnel.go, so the signature is byte-identical
// to upstream's. A consumer that hand-wrote a lookalike gets checked too, which is
// the desired outcome and not an accident.
func targetPath(pass *analysis.Pass) (string, bool) {
	// An explicit -pkg naming this very package: the funnel is declared here and the
	// operator said so, which outranks any inference below.
	if pass.Pkg.Path() == pkgPath {
		return pkgPath, true
	}
	// The imported funnel wins when both apply: a package may declare its own
	// forwarder named Call while still calling ffi.Call underneath, and the calls
	// worth checking there are the ones into ffi.
	if slices.ContainsFunc(pass.Pkg.Imports(), func(p *types.Package) bool {
		return p.Path() == pkgPath
	}) {
		return pkgPath, true
	}
	if declaresFunnel(pass.Pkg) {
		return pass.Pkg.Path(), true
	}
	return "", false
}

// declaresFunnel reports whether pkg exports ffi's Call funnel:
//
//	func Call(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, r2, r3 uintptr)
//
// The array length is not checked, so a consumer that raised MaxArgs still matches.
func declaresFunnel(pkg *types.Package) bool {
	fn, _ := pkg.Scope().Lookup("Call").(*types.Func)
	if fn == nil {
		return false
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil || sig.Params().Len() != 4 || sig.Results().Len() != 3 {
		return false
	}
	if !isBasic(sig.Params().At(0).Type(), types.Uintptr) ||
		!isBasic(sig.Params().At(1).Type(), types.Int) ||
		!isBasic(sig.Params().At(3).Type(), types.Uint32) {
		return false
	}
	ptr, _ := sig.Params().At(2).Type().(*types.Pointer)
	if ptr == nil {
		return false
	}
	arr, _ := ptr.Elem().Underlying().(*types.Array)
	return arr != nil && isBasic(arr.Elem(), types.Uintptr)
}

func isBasic(t types.Type, kind types.BasicKind) bool {
	b, _ := t.Underlying().(*types.Basic)
	return b != nil && b.Kind() == kind
}

// ignoreSet holds the //ffivet:ignore directives in a package, keyed by the line a
// directive covers. A directive covers its own line, so it can trail the offending
// expression, and the line after it, so it can sit above a long call.
type ignoreSet map[ignoreKey]bool

type ignoreKey struct {
	file string
	line int
}

const ignoreDirective = "//ffivet:ignore"

// collectIgnores reads the //ffivet:ignore directives out of a package's comments.
// A directive must carry a reason: an unexplained suppression is indistinguishable
// from a forgotten one, and this analyzer earns its keep by being noisy in the right
// places, so silencing it should cost a sentence. A bare directive suppresses
// nothing and is reported, which fails the same CI the author was trying to pass.
func collectIgnores(pass *analysis.Pass) ignoreSet {
	ig := make(ignoreSet)
	for _, f := range pass.Files {
		for _, group := range f.Comments {
			for _, c := range group.List {
				text, ok := strings.CutPrefix(c.Text, ignoreDirective)
				if !ok {
					continue
				}
				pos := pass.Fset.Position(c.Pos())
				if strings.TrimSpace(text) == "" {
					pass.Reportf(c.Pos(), "%s needs a reason: %s <why this laundering is safe>", ignoreDirective, ignoreDirective)
					continue
				}
				ig[ignoreKey{pos.Filename, pos.Line}] = true
				ig[ignoreKey{pos.Filename, pos.Line + 1}] = true
			}
		}
	}
	return ig
}

// report emits a diagnostic unless an //ffivet:ignore directive covers its line.
// Under -report-ignored the suppression is reported anyway, marked, so an audit can
// see the whole picture and a reviewer can tell a live finding from a waived one.
func report(pass *analysis.Pass, ig ignoreSet, pos token.Pos, msg string) {
	p := pass.Fset.Position(pos)
	if ig[ignoreKey{p.Filename, p.Line}] {
		if reportIgnored {
			pass.Reportf(pos, "(suppressed by %s) %s", ignoreDirective, msg)
		}
		return
	}
	pass.Reportf(pos, "%s", msg)
}

// checkFunc analyzes a single function body. It scans only the statements directly
// in this body (not nested func literals, which are analyzed as their own units),
// so a keep-alive in a sibling closure does not mask a leak here. funcs is the
// configured entry-point set from targetFuncs.
func checkFunc(pass *analysis.Pass, ig ignoreSet, body, enclosingBody *ast.BlockStmt, funcs map[string]bool, target string) {
	calls := ffiCalls(pass, body, funcs, target)
	if len(calls) == 0 {
		return
	}
	launders := launderSites(pass, body)
	guards := guardSites(pass, body)

	if checkEmpty {
		checkEmptySliceIndexing(pass, ig, body, enclosingBody, launders, calls)
	}

	if opaqueArgs {
		checkOpaqueArgs(pass, ig, body, calls)
	}

	if len(calls) == 0 {
		return
	}

	for _, l := range launders {
		call, ok := callFor(calls, l.pos)
		if !ok {
			// A laundering with no ffi call it can feed in this function; skip it.
			continue
		}
		if targetPins && slices.ContainsFunc(calls, func(c *ast.CallExpr) bool {
			return isDirectArg(c, l.conv)
		}) {
			continue // the conversion is a target-call argument: the callee pins it
		}
		ok, strong := covered(l, guards, call.End())
		if ok && (strong || !requirePinner) {
			continue
		}
		if ok {
			// Covered only by a bare KeepAlive, which -require-pinner rejects.
			report(pass, ig, l.pos, strictDiagMsg)
			continue
		}
		report(pass, ig, l.pos, diagMsg)
	}
}

// checkOpaqueArgs reports ffi-call arguments whose value reaches this frame from
// somewhere else, so the intraprocedural laundering check above cannot apply to them.
//
// This exists because the ordinary check fails silently on such a call. objc's Send
// path is the motivating case: the unsafe.Pointer→uintptr conversion happens in
// tryFastArgs, the result travels as a []uintptr through Send, and the ffi call
// happens in fastSend — three frames from the laundering. ffivet examined every one
// of those frames, found no conversion feeding a call, and exited 0. A consumer reads
// that as "clean"; it means "none of your call sites were checked."
//
// Every argument is examined, including the first. Skipping it as "the function
// pointer" is tempting and wrong: the RegisterFunc shape (a package-level
// func-typed var) has no fn parameter at all, so position 0 there is real data. The
// funnel shapes that do take fn first pass it as a local, a field, or a conversion,
// all of which opaqueProvenance already treats as visible.
func checkOpaqueArgs(pass *analysis.Pass, ig ignoreSet, body *ast.BlockStmt, calls []*ast.CallExpr) {
	for _, call := range calls {
		for _, arg := range call.Args {
			kind, ok := opaqueProvenance(pass, body, ast.Unparen(arg))
			if !ok {
				continue
			}
			msg := opaqueDiagMsg
			if isUnsafePointerExpr(pass, ast.Unparen(arg)) {
				msg = opaquePointerDiagMsg
			}
			report(pass, ig, arg.Pos(), fmt.Sprintf(msg, kind))
		}
	}
}

// opaqueProvenance reports whether expr is a uintptr whose origin lies outside this
// function body, naming the shape that makes it opaque.
//
// Only three shapes qualify, each syntactically unambiguous: an index into a slice or
// array, the result of a call, and an identifier bound outside this body (a parameter
// or a captured variable). A conversion is transparent and is followed through to its
// operand, so uintptr(args[i]) reports as a slice element rather than being missed.
//
// Deliberately excluded: field selectors (p.fnPtr), package-level variables, and
// literals. Those are how a funnel names a stored symbol address, and treating them
// as opaque would bury the real findings — rdma's six production call sites pass
// exactly that shape alongside their in-frame conversions.
func opaqueProvenance(pass *analysis.Pass, body *ast.BlockStmt, expr ast.Expr) (string, bool) {
	if !isUintptr(pass, expr) && !isUnsafePointerExpr(pass, expr) {
		return "", false
	}
	switch e := expr.(type) {
	case *ast.IndexExpr:
		return "a slice or array element", true
	case *ast.CallExpr:
		// A conversion written here is itself the visible provenance, whatever it
		// converts: uintptr(unsafe.Pointer(p)) is a laundering the ordinary check
		// already handles, and uintptr(handle) is an integer widening. Recursing
		// into the operand instead reported every rdma site, because those pass
		// uintptr(cq) where cq is a parameter of a uintptr-based handle type.
		//
		// The cost of stopping here is that uintptr(x[i]) — a conversion wrapping
		// an opaque operand — goes unreported. That shape does occur: a survey of
		// tmc/apple found two sites, x/ane/surface.go:113-114, converting
		// CFStringRef/CFNumberRef elements. Both are C-allocated, so terminating is
		// correct there rather than merely lucky. The rule is safe for laundering
		// that runs pointer→uintptr, which is the direction every funnel here uses;
		// a tree that stores already-laundered words and converts them at the call
		// would defeat it.
		if isConversion(pass, e) {
			return "", false
		}
		return "a call result", true
	case *ast.Ident:
		v, ok := pass.TypesInfo.ObjectOf(e).(*types.Var)
		if !ok || v.Parent() == nil {
			return "", false
		}
		if v.Parent().Parent() == types.Universe {
			return "", false // package scope: a stored symbol, not a laundered pointer
		}
		if v.Pos() >= body.Pos() && v.Pos() <= body.End() {
			return "", false // declared in this frame; the ordinary check covers it
		}
		return "a parameter or captured variable", true
	}
	return "", false
}

// isUnsafePointer reports whether expr's type is unsafe.Pointer.
//
// An unsafe.Pointer argument is not a laundering — the GC does trace it, so the
// object stays live while the value is in a Go frame. The hazard is the other two
// halves of the same problem: nothing pins it, so the object may move during the
// call, and if the callee retains the address past the call there is no Go
// reference left at all. purego's RegisterLibFunc converts to uintptr inside its
// own generated closure, so no conversion appears in consumer source and the
// laundering check has nothing to match on.
func isUnsafePointerExpr(pass *analysis.Pass, expr ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(expr)
	return t != nil && isUnsafePointer(t)
}

// isUintptr reports whether expr's type is exactly uintptr.
func isUintptr(pass *analysis.Pass, expr ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(expr)
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Kind() == types.Uintptr
}

// isDirectArg reports whether conv is itself one of call's argument expressions
// (modulo parentheses). This mirrors the compiler's //go:uintptrescapes rewrite
// (cmd/compile/internal/escape.rewriteArgument), which pins a pointer only when the
// argument is syntactically an unsafe.Pointer-to-uintptr conversion. A conversion
// nested deeper in the argument — behind arithmetic, a named-uintptr detour, or
// another call — or assigned to a local first is invisible to the rewrite: the
// target receives a plain integer and pins nothing.
func isDirectArg(call *ast.CallExpr, conv *ast.CallExpr) bool {
	for _, arg := range call.Args {
		if ast.Unparen(arg) == conv {
			return true
		}
	}
	return false
}

// callFor returns the ffi call a laundering at pos feeds: the call whose source
// extent contains pos (an inline argument), else the first call that starts at or
// after pos (the arguments-then-call idiom).
func callFor(calls []*ast.CallExpr, pos token.Pos) (*ast.CallExpr, bool) {
	var best *ast.CallExpr
	for _, c := range calls {
		if c.Pos() <= pos && pos <= c.End() {
			return c, true // laundering is inside this call's arguments
		}
		if c.Pos() >= pos && (best == nil || c.Pos() < best.Pos()) {
			best = c
		}
	}
	return best, best != nil
}

// covered reports whether laundering l is protected by a guard, and whether that
// protection is strong: a runtime.Pinner.Pin (movement-sound) or a guard whose
// argument could not be resolved (conservatively trusted). A plain
// runtime.KeepAlive is a weak guard — it satisfies the default mode but not
// -require-pinner — and must appear after the call (guard position strictly after
// afterPos, the call's end). A guard whose effect is not tied to its source
// position — a Pin (which brackets the call) or a deferred KeepAlive (which runs
// at function return) — counts wherever it appears. When l names a concrete
// variable, the guard must cover that same variable (or be an unresolvable guard
// we conservatively trust). When l's root is unknown, any qualifying guard
// suffices (coarse fallback — no false positives).
func covered(l launderSite, guards []guardSite, afterPos token.Pos) (ok, strong bool) {
	for _, g := range guards {
		if !g.anyOrder && g.pos <= afterPos {
			continue // a positional KeepAlive must come AFTER the call
		}
		if l.root == nil || g.anyMode || g.covers == l.root {
			if g.pin || g.anyMode {
				return true, true
			}
			ok = true // a bare KeepAlive; keep looking for a strong guard
		}
	}
	return ok, false
}

// ffiCalls returns every ffi.Call* call expression in body, excluding nested func
// literals. funcs is the configured entry-point set from targetFuncs, computed
// once per run rather than per call expression.
func ffiCalls(pass *analysis.Pass, body *ast.BlockStmt, funcs map[string]bool, target string) []*ast.CallExpr {
	var out []*ast.CallExpr
	walkNoNestedFuncs(body, func(n ast.Node) {
		if call, ok := n.(*ast.CallExpr); ok && isFFICall(pass, call, funcs, target) {
			out = append(out, call)
		}
	})
	return out
}

// isFFICall reports whether call invokes a configured call entry point in the
// target package. The call may be package-qualified (ffi.Call) or, for the ejected
// funnel analyzed in its own package, a bare identifier (Call).
//
// A function-typed VARIABLE counts as well as a declared function. purego's
// RegisterFunc idiom stores the call entry point in a package-level
// `var msgSend1 func(id, sel, a1 uintptr) uintptr` and populates it at init; the
// call site is then indistinguishable from a function call except in the type
// system. Accepting only *types.Func meant every such funnel was invisible — not
// unchecked, unmatchable — so a run naming one in -funcs found no calls and exited
// 0. That is the dominant shape in tmc/apple's objc package and in mlx-go's
// registerLibFunc wrappers.
func isFFICall(pass *analysis.Pass, call *ast.CallExpr, funcs map[string]bool, target string) bool {
	var obj types.Object
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		obj = pass.TypesInfo.Uses[fun.Sel]
	case *ast.Ident:
		obj = pass.TypesInfo.Uses[fun]
	}
	switch o := obj.(type) {
	case *types.Func:
	case *types.Var:
		// Only a variable of function type, and only one at package scope: a local
		// holding a closure is not a stable entry point to name in -funcs.
		if _, ok := o.Type().Underlying().(*types.Signature); !ok {
			return false
		}
		if o.Parent() == nil || o.Parent().Parent() != types.Universe {
			return false
		}
	default:
		return false
	}
	if obj.Pkg() == nil || obj.Pkg().Path() != target {
		return false
	}
	name := obj.Name()
	if funcs != nil {
		return funcs[name]
	}
	// Empty -funcs: any exported name starting with "Call" (Call, CallFloat, and
	// the generated Call<N>... wrappers of an ejected funnel).
	return len(name) >= 4 && name[:4] == "Call"
}

// launderSites finds every place a Go pointer becomes a uintptr in body.
func launderSites(pass *analysis.Pass, body *ast.BlockStmt) []launderSite {
	var out []launderSite
	walkNoNestedFuncs(body, func(n ast.Node) {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return
		}
		// A conversion to uintptr (builtin or a named type whose underlying is
		// uintptr) whose operand carries an unsafe.Pointer of a Go pointer.
		if !isConversionToUintptr(pass, call) {
			return
		}
		if !derivesFromGoPointer(pass, call.Args[0]) {
			return
		}
		out = append(out, launderSite{pos: call.Pos(), conv: call, root: rootVar(pass, call.Args[0])})
	})
	return out
}

// isConversionToUintptr reports whether call is a type conversion whose target
// type's underlying type is uintptr (covers `uintptr(x)` and `T(x)` where T is a
// defined type with underlying uintptr).
func isConversionToUintptr(pass *analysis.Pass, call *ast.CallExpr) bool {
	var tn *types.TypeName
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		tn, _ = pass.TypesInfo.Uses[fun].(*types.TypeName)
	case *ast.SelectorExpr:
		tn, _ = pass.TypesInfo.Uses[fun.Sel].(*types.TypeName)
	}
	if tn == nil {
		return false
	}
	basic, ok := tn.Type().Underlying().(*types.Basic)
	return ok && basic.Kind() == types.Uintptr
}

// derivesFromGoPointer reports whether expr is, or is derived from, an
// unsafe.Pointer that points at Go memory: unsafe.Pointer(&x), a variable of type
// unsafe.Pointer, or unsafe.Add/unsafe.Slice over such a value. It does not treat an
// unsafe.Pointer returned by an ordinary function or method call as Go memory: that
// is the C-owned-handle idiom (e.g. arr.Ptr()), which the GC does not manage and
// which must not be flagged.
func derivesFromGoPointer(pass *analysis.Pass, expr ast.Expr) bool {
	switch e := ast.Unparen(expr).(type) {
	case *ast.CallExpr:
		// unsafe.Add(ptr, n) / unsafe.Slice(ptr, n): recurse into the base pointer.
		if name, ok := unsafeFuncName(pass, e); ok && (name == "Add" || name == "Slice") && len(e.Args) >= 1 {
			return derivesFromGoPointer(pass, e.Args[0])
		}
		// unsafe.Pointer(x) and other type conversions: classify by the operand.
		if isConversion(pass, e) {
			break
		}
		// An ordinary call returning unsafe.Pointer (arr.Ptr()): a C-owned handle of
		// unknown provenance, not Go memory the GC tracks. Do not flag.
		return false
	}
	t := pass.TypesInfo.TypeOf(expr)
	if t == nil {
		return false
	}
	if !isUnsafePointer(t) {
		return false
	}
	// It is an unsafe.Pointer. Treat it as Go memory unless it is plainly derived
	// from another uintptr (the unsafe.Pointer(uintptr(...)) round-trip used for C
	// addresses). Being conservative here means: if in doubt, flag it.
	if conv, ok := ast.Unparen(expr).(*ast.CallExpr); ok && len(conv.Args) == 1 {
		if bt := pass.TypesInfo.TypeOf(conv.Args[0]); bt != nil {
			if b, ok := bt.Underlying().(*types.Basic); ok && b.Kind() == types.Uintptr {
				return false // unsafe.Pointer(someUintptr): a raw address, not Go memory
			}
		}
	}
	return true
}

// isConversion reports whether call is a type conversion (its callee names a type)
// rather than an ordinary function or method call.
func isConversion(pass *analysis.Pass, call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		_, ok := pass.TypesInfo.Uses[fun].(*types.TypeName)
		return ok
	case *ast.SelectorExpr:
		_, ok := pass.TypesInfo.Uses[fun.Sel].(*types.TypeName)
		return ok
	case *ast.ParenExpr:
		return false
	}
	return false
}

// rootVar returns the underlying Go variable a laundered expression refers to, for
// coverage matching, or nil if it is not a simple variable reference. It peels
// conversions, unsafe.Pointer/Add/Slice, address-of, index, and field selection to
// find the base identifier.
func rootVar(pass *analysis.Pass, expr ast.Expr) *types.Var {
	for {
		switch e := ast.Unparen(expr).(type) {
		case *ast.CallExpr:
			if len(e.Args) >= 1 {
				expr = e.Args[0] // unsafe.Pointer(x), unsafe.Add(p,..), uintptr(x)
				continue
			}
			return nil
		case *ast.UnaryExpr:
			if e.Op == token.AND {
				expr = e.X // &x
				continue
			}
			return nil
		case *ast.IndexExpr:
			expr = e.X // x[i]
			continue
		case *ast.SelectorExpr:
			// Field selection s.f: root is s. If the selector is a package-qualified
			// identifier it is not a variable; TypesInfo tells us.
			if v, ok := pass.TypesInfo.Uses[e.Sel].(*types.Var); ok && v.IsField() {
				expr = e.X
				continue
			}
			if v, ok := pass.TypesInfo.Uses[e.Sel].(*types.Var); ok {
				return v
			}
			return nil
		case *ast.Ident:
			if v, ok := pass.TypesInfo.Uses[e].(*types.Var); ok {
				return v
			}
			if v, ok := pass.TypesInfo.Defs[e].(*types.Var); ok {
				return v
			}
			return nil
		default:
			return nil
		}
	}
}

// guardSites finds runtime.KeepAlive and runtime.Pinner.Pin calls in body. A
// KeepAlive invoked by a defer statement is marked anyOrder: it runs at function
// return, so it protects a call regardless of its source position.
func guardSites(pass *analysis.Pass, body *ast.BlockStmt) []guardSite {
	deferred := deferredCallPositions(body)
	var out []guardSite
	walkNoNestedFuncs(body, func(n ast.Node) {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return
		}
		fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
		if !ok {
			return
		}
		isKeepAlive := fn.Pkg() != nil && fn.Pkg().Path() == "runtime" && fn.Name() == "KeepAlive"
		isPin := fn.Name() == "Pin" && recvIsPinner(fn)
		if !isKeepAlive && !isPin {
			return
		}
		g := guardSite{pos: call.Pos(), pin: isPin, anyOrder: isPin || deferred[call.Pos()]}
		if len(call.Args) >= 1 {
			g.covers = rootVar(pass, call.Args[0])
		}
		if g.covers == nil {
			g.anyMode = true // could not resolve the argument; trust it broadly
		}
		out = append(out, g)
	})
	return out
}

// deferredCallPositions returns the position of every call expression that is the
// operand of a defer statement in body (excluding nested func literals).
func deferredCallPositions(body *ast.BlockStmt) map[token.Pos]bool {
	out := map[token.Pos]bool{}
	walkNoNestedFuncs(body, func(n ast.Node) {
		if d, ok := n.(*ast.DeferStmt); ok && d.Call != nil {
			out[d.Call.Pos()] = true
		}
	})
	return out
}

// recvIsPinner reports whether fn is a method on runtime.Pinner.
func recvIsPinner(fn *types.Func) bool {
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return false
	}
	t := sig.Recv().Type()
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj.Pkg() != nil && obj.Pkg().Path() == "runtime" && obj.Name() == "Pinner"
}

func unsafeFuncName(pass *analysis.Pass, call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if pkg, ok := sel.X.(*ast.Ident); ok {
		if pn, ok := pass.TypesInfo.Uses[pkg].(*types.PkgName); ok && pn.Imported().Path() == "unsafe" {
			return sel.Sel.Name, true
		}
	}
	return "", false
}

func isUnsafePointer(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Kind() == types.UnsafePointer
}

// walkNoNestedFuncs visits nodes in n but does not descend into nested function
// literals, so each function is analyzed as its own unit.
func walkNoNestedFuncs(n ast.Node, visit func(ast.Node)) {
	ast.Inspect(n, func(cur ast.Node) bool {
		if cur == nil {
			return false
		}
		if _, ok := cur.(*ast.FuncLit); ok && cur != n {
			return false // do not descend into a nested closure
		}
		visit(cur)
		return true
	})
}

// checkEmptySliceIndexing reports &s[i] on a slice reaching a call entry point
// with nothing to prove the slice is non-empty. The index panics before any Pin
// runs, so this is a distinct failure from the liveness contract the rest of the
// analyzer enforces, and it is gated behind -check-empty-slice.
func checkEmptySliceIndexing(pass *analysis.Pass, ig ignoreSet, body, enclosingBody *ast.BlockStmt, launders []launderSite, calls []*ast.CallExpr) {
	reported := make(map[token.Pos]bool)

	checkExpr := func(expr ast.Expr) {
		if expr == nil {
			return
		}
		ast.Inspect(expr, func(n ast.Node) bool {
			unary, ok := n.(*ast.UnaryExpr)
			if !ok || unary.Op != token.AND {
				return true
			}
			idxExpr, ok := ast.Unparen(unary.X).(*ast.IndexExpr)
			if !ok {
				return true
			}
			t := pass.TypesInfo.TypeOf(idxExpr.X)
			if t == nil {
				return true
			}
			if _, ok := t.Underlying().(*types.Slice); !ok {
				return true // Not a slice (e.g. array [N]T has fixed size)
			}
			sVar := rootVar(pass, idxExpr.X)
			pos := unary.Pos()
			if reported[pos] {
				return true
			}
			if !hasDominatingLengthCheck(pass, body, enclosingBody, sVar, pos) {
				reported[pos] = true
				report(pass, ig, pos, emptySliceDiagMsg)
			}
			return true
		})
	}

	for _, l := range launders {
		checkExpr(l.conv)
	}
	for _, c := range calls {
		for _, arg := range c.Args {
			checkExpr(arg)
		}
	}
}

func hasDominatingLengthCheck(pass *analysis.Pass, body *ast.BlockStmt, enclosingBody *ast.BlockStmt, sVar *types.Var, indexPos token.Pos) bool {
	if sVar == nil {
		return false
	}

	if !isSingleAssignmentVar(pass, enclosingBody, sVar) {
		return false
	}

	if isEnclosedInRangeLoop(pass, body, sVar, indexPos) || isEnclosedInRangeLoop(pass, enclosingBody, sVar, indexPos) {
		return true
	}

	if isEnclosedInGuardedIf(pass, body, sVar, indexPos) || isEnclosedInGuardedIf(pass, enclosingBody, sVar, indexPos) {
		return true
	}

	if hasEarlyReturnGuardBefore(pass, body, sVar, indexPos) || hasEarlyReturnGuardBefore(pass, enclosingBody, sVar, indexPos) {
		return true
	}

	if isSingleAssignmentNonEmpty(pass, body, enclosingBody, sVar, indexPos) {
		return true
	}

	return false
}

func isEnclosedInRangeLoop(pass *analysis.Pass, body *ast.BlockStmt, sVar *types.Var, indexPos token.Pos) bool {
	found := false
	walkNoNestedFuncs(body, func(n ast.Node) {
		r, ok := n.(*ast.RangeStmt)
		if !ok {
			return
		}
		if r.Pos() <= indexPos && indexPos <= r.End() {
			if rootVar(pass, r.X) == sVar {
				found = true
			}
		}
	})
	return found
}

// isEnclosedInGuardedIf reports whether indexPos falls inside an if branch whose
// condition establishes that sVar is non-empty: the then-branch of a positive
// length check, or the else-branch of an emptiness test.
func isEnclosedInGuardedIf(pass *analysis.Pass, body *ast.BlockStmt, sVar *types.Var, indexPos token.Pos) bool {
	found := false
	walkNoNestedFuncs(body, func(n ast.Node) {
		stmt, ok := n.(*ast.IfStmt)
		if !ok {
			return
		}
		if stmt.Body != nil && stmt.Body.Pos() <= indexPos && indexPos <= stmt.Body.End() {
			if isLengthCheckTrue(pass, stmt.Cond, sVar) {
				found = true
			}
		}
		if stmt.Else != nil && stmt.Else.Pos() <= indexPos && indexPos <= stmt.Else.End() {
			if isLengthCheckFalse(pass, stmt.Cond, sVar) {
				found = true
			}
		}
	})
	return found
}

func hasEarlyReturnGuardBefore(pass *analysis.Pass, body *ast.BlockStmt, sVar *types.Var, indexPos token.Pos) bool {
	found := false
	walkNoNestedFuncs(body, func(n ast.Node) {
		ifStmt, ok := n.(*ast.IfStmt)
		if !ok {
			return
		}
		if ifStmt.End() < indexPos {
			if isLengthCheckFalse(pass, ifStmt.Cond, sVar) && endsWithTerminatingStmt(ifStmt.Body) {
				found = true
			}
		}
	})
	return found
}

func isLengthCheckTrue(pass *analysis.Pass, cond ast.Expr, sVar *types.Var) bool {
	if cond == nil {
		return false
	}
	cond = ast.Unparen(cond)
	switch c := cond.(type) {
	case *ast.BinaryExpr:
		if c.Op == token.LAND {
			return isLengthCheckTrue(pass, c.X, sVar) || isLengthCheckTrue(pass, c.Y, sVar)
		}
		if isLenOrCapCall(pass, c.X, sVar) {
			if val, ok := constantIntVal(c.Y); ok {
				switch c.Op {
				case token.GTR:
					return val >= 0
				case token.GEQ:
					return val >= 1
				case token.NEQ:
					return val == 0
				}
			}
		} else if isLenOrCapCall(pass, c.Y, sVar) {
			if val, ok := constantIntVal(c.X); ok {
				switch c.Op {
				case token.LSS:
					return val >= 0
				case token.LEQ:
					return val >= 1
				case token.NEQ:
					return val == 0
				}
			}
		}
	}
	return false
}

func isLengthCheckFalse(pass *analysis.Pass, cond ast.Expr, sVar *types.Var) bool {
	if cond == nil {
		return false
	}
	cond = ast.Unparen(cond)
	switch c := cond.(type) {
	case *ast.BinaryExpr:
		if c.Op == token.LOR {
			return isLengthCheckFalse(pass, c.X, sVar) || isLengthCheckFalse(pass, c.Y, sVar)
		}
		// The bounds are exact, not <=. A length is never negative, so len(s) < 0
		// and len(s) <= -1 are conditions that cannot hold; crediting them as
		// proof of emptiness would accept an if body that never runs as a guard.
		if isLenOrCapCall(pass, c.X, sVar) {
			if val, ok := constantIntVal(c.Y); ok {
				switch c.Op {
				case token.EQL:
					return val == 0
				case token.LSS:
					return val == 1
				case token.LEQ:
					return val == 0
				}
			}
		} else if isLenOrCapCall(pass, c.Y, sVar) {
			if val, ok := constantIntVal(c.X); ok {
				switch c.Op {
				case token.EQL:
					return val == 0
				case token.GTR:
					return val == 1
				case token.GEQ:
					return val == 0
				}
			}
		}
	}
	return false
}

func isLenOrCapCall(pass *analysis.Pass, expr ast.Expr, sVar *types.Var) bool {
	if expr == nil {
		return false
	}
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	var name string
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		if builtin, ok := pass.TypesInfo.Uses[fn].(*types.Builtin); ok {
			name = builtin.Name()
		} else {
			name = fn.Name
		}
	}
	if name != "len" && name != "cap" {
		return false
	}
	return rootVar(pass, call.Args[0]) == sVar
}

// constantIntVal returns the value of an untyped integer literal. Base 0 lets
// strconv apply Go's own literal syntax, so 0x10 and 1_000 parse as the compiler
// reads them; a %d scan would stop at the x and report 16 as 0.
func constantIntVal(expr ast.Expr) (int64, bool) {
	if expr == nil {
		return 0, false
	}
	lit, ok := ast.Unparen(expr).(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	val, err := strconv.ParseInt(lit.Value, 0, 64)
	if err != nil {
		return 0, false
	}
	return val, true
}

func endsWithTerminatingStmt(block *ast.BlockStmt) bool {
	if block == nil || len(block.List) == 0 {
		return false
	}
	last := block.List[len(block.List)-1]
	return isTerminatingStmt(last)
}

func isTerminatingStmt(stmt ast.Stmt) bool {
	switch s := stmt.(type) {
	case *ast.ReturnStmt, *ast.BranchStmt:
		return true
	case *ast.ExprStmt:
		if call, ok := s.X.(*ast.CallExpr); ok {
			if fnIdent, ok := call.Fun.(*ast.Ident); ok {
				return fnIdent.Name == "panic"
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				name := sel.Sel.Name
				if pkgIdent, ok := sel.X.(*ast.Ident); ok {
					pkg := pkgIdent.Name
					if (pkg == "log" && (name == "Fatal" || name == "Fatalf" || name == "Panic" || name == "Panicf")) ||
						(pkg == "os" && name == "Exit") {
						return true
					}
				}
			}
		}
	case *ast.IfStmt:
		return isTerminatingStmt(s.Body) && s.Else != nil && isTerminatingStmt(s.Else)
	case *ast.BlockStmt:
		return endsWithTerminatingStmt(s)
	}
	return false
}

func isSingleAssignmentVar(pass *analysis.Pass, body *ast.BlockStmt, sVar *types.Var) bool {
	if sVar == nil || body == nil {
		return false
	}

	assignCount := 0
	hasAddressTaken := false

	ast.Inspect(body, func(n ast.Node) bool {
		switch stmt := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range stmt.Lhs {
				if rootVar(pass, lhs) == sVar {
					assignCount++
				}
			}
			for _, rhs := range stmt.Rhs {
				ast.Inspect(rhs, func(node ast.Node) bool {
					if u, ok := node.(*ast.UnaryExpr); ok && u.Op == token.AND {
						if ident, ok := ast.Unparen(u.X).(*ast.Ident); ok {
							if v, ok := pass.TypesInfo.Uses[ident].(*types.Var); ok && v == sVar {
								hasAddressTaken = true
							}
						}
					}
					return true
				})
			}
		case *ast.ValueSpec:
			for _, name := range stmt.Names {
				if v, ok := pass.TypesInfo.Defs[name].(*types.Var); ok && v == sVar {
					assignCount++
				}
			}
		}
		return true
	})

	if hasAddressTaken {
		return false
	}

	if isLocalVarInBody(pass, body, sVar) {
		return assignCount == 1
	}
	return assignCount == 0
}

func isLocalVarInBody(pass *analysis.Pass, body *ast.BlockStmt, sVar *types.Var) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch stmt := n.(type) {
		case *ast.AssignStmt:
			if stmt.Tok == token.DEFINE {
				for _, lhs := range stmt.Lhs {
					if ident, ok := ast.Unparen(lhs).(*ast.Ident); ok {
						if v, ok := pass.TypesInfo.Defs[ident].(*types.Var); ok && v == sVar {
							found = true
						}
					}
				}
			}
		case *ast.ValueSpec:
			for _, name := range stmt.Names {
				if v, ok := pass.TypesInfo.Defs[name].(*types.Var); ok && v == sVar {
					found = true
				}
			}
		}
		return !found
	})
	return found
}

func isSingleAssignmentNonEmpty(pass *analysis.Pass, body *ast.BlockStmt, enclosingBody *ast.BlockStmt, sVar *types.Var, indexPos token.Pos) bool {
	if sVar == nil {
		return false
	}

	var defStmt ast.Node
	var defRHS ast.Expr

	inspectTarget := body
	if enclosingBody != nil {
		inspectTarget = enclosingBody
	}

	ast.Inspect(inspectTarget, func(n ast.Node) bool {
		switch stmt := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range stmt.Lhs {
				if rootVar(pass, lhs) == sVar {
					defStmt = stmt
					if i < len(stmt.Rhs) {
						defRHS = stmt.Rhs[i]
					}
				}
			}
		case *ast.ValueSpec:
			for i, name := range stmt.Names {
				if v, ok := pass.TypesInfo.Defs[name].(*types.Var); ok && v == sVar {
					defStmt = stmt
					if i < len(stmt.Values) {
						defRHS = stmt.Values[i]
					}
				}
			}
		}
		return true
	})

	if defStmt == nil || defRHS == nil {
		return false
	}

	if defStmt.Pos() >= indexPos {
		return false
	}

	return isNonEmptyExpr(pass, defRHS)
}

// isNonEmptyExpr reports whether expr evaluates to a slice with at least one
// element, from the expression alone: a composite literal with elements, or an
// append that adds at least one. Both are local facts about the defining
// statement; the caller is responsible for establishing that nothing between
// there and the index site reassigns the variable.
func isNonEmptyExpr(pass *analysis.Pass, expr ast.Expr) bool {
	if expr == nil {
		return false
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.CompositeLit:
		return len(e.Elts) > 0
	case *ast.CallExpr:
		fn, ok := ast.Unparen(e.Fun).(*ast.Ident)
		if !ok {
			return false
		}
		if builtin, ok := pass.TypesInfo.Uses[fn].(*types.Builtin); ok {
			return builtin.Name() == "append" && len(e.Args) >= 2
		}
	}
	return false
}
