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
// It is a lint, not a proof: it does not follow a pointer laundered through
// another function or stored on the heap, and when it cannot identify the laundered
// variable it falls back to accepting any post-call keep-alive. Treat a clean run
// as "no obvious violation," not "provably safe"; the liveness contract on ffi.Call
// still governs.
package main

import (
	"flag"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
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

	insp.Preorder([]ast.Node{(*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)}, func(n ast.Node) {
		var body *ast.BlockStmt
		switch fn := n.(type) {
		case *ast.FuncDecl:
			body = fn.Body
		case *ast.FuncLit:
			body = fn.Body
		}
		if body != nil {
			checkFunc(pass, body, funcs, target)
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

// checkFunc analyzes a single function body. It scans only the statements directly
// in this body (not nested func literals, which are analyzed as their own units),
// so a keep-alive in a sibling closure does not mask a leak here. funcs is the
// configured entry-point set from targetFuncs.
func checkFunc(pass *analysis.Pass, body *ast.BlockStmt, funcs map[string]bool, target string) {
	calls := ffiCalls(pass, body, funcs, target)
	if len(calls) == 0 {
		return
	}
	launders := launderSites(pass, body)
	guards := guardSites(pass, body)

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
			pass.Reportf(l.pos, strictDiagMsg)
			continue
		}
		pass.Reportf(l.pos, diagMsg)
	}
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
func isFFICall(pass *analysis.Pass, call *ast.CallExpr, funcs map[string]bool, target string) bool {
	var fn *types.Func
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		fn, _ = pass.TypesInfo.Uses[fun.Sel].(*types.Func)
	case *ast.Ident:
		fn, _ = pass.TypesInfo.Uses[fun].(*types.Func)
	}
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != target {
		return false
	}
	name := fn.Name()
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
