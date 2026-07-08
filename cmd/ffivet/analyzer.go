// Package main implements ffivet, a go vet analyzer that flags Go pointers
// passed to github.com/tmc/ffi calls without being kept alive across the call.
//
// ffi.CallN and the ffi.Call* convenience wrappers take C-pointer arguments as
// bare uintptr values. The garbage collector does not treat a uintptr as a
// reference, so a Go object whose only live reference is a
// uintptr(unsafe.Pointer(x)) argument can be moved or collected during the call,
// leaving the C function to dereference freed or relocated memory. The fix is to
// keep the object alive for the duration of the call — with runtime.KeepAlive, a
// pinned runtime.Pinner, or by allocating it in C memory.
//
// ffivet reports each uintptr(unsafe.Pointer(...)) expression that flows into an
// ffi call argument unless the enclosing function keeps the pointer alive. It is a
// lint, not a proof: it catches the common hand-written mistake but does not
// follow pointers laundered through other functions or stored in the heap. Treat a
// clean run as "no obvious violation," not "provably safe"; the liveness contract
// on ffi.CallN still governs.
package main

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

const ffiPkgPath = "github.com/tmc/ffi"

// analyzer is the ffivet Analyzer. It reports Go pointers converted to uintptr
// and passed to an ffi call without a keep-alive escort in the same function.
var analyzer = &analysis.Analyzer{
	Name:     "ffivet",
	Doc:      "report Go pointers passed to ffi calls without being kept alive across the call",
	URL:      "https://pkg.go.dev/github.com/tmc/ffi/cmd/ffivet",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	// Skip packages that do not import ffi at all: nothing to check.
	if !imports(pass.Pkg, ffiPkgPath) {
		return nil, nil
	}

	insp := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)

	// The dangerous unit is a function that calls an ffi.Call* function while
	// laundering a Go pointer through uintptr(unsafe.Pointer(...)). The laundering
	// and the call are usually separate statements — the pointer is written into an
	// ints array that is passed to the call later — so scan whole function bodies
	// rather than individual call arguments. A single keep-alive precaution
	// (runtime.KeepAlive or a pinned runtime.Pinner) anywhere in the function
	// suppresses the report: ffivet trusts the author took care of liveness.
	insp.Preorder([]ast.Node{(*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)}, func(n ast.Node) {
		var body *ast.BlockStmt
		switch fn := n.(type) {
		case *ast.FuncDecl:
			body = fn.Body
		case *ast.FuncLit:
			body = fn.Body
		}
		if body == nil {
			return
		}
		if !callsFFI(pass, body) {
			return
		}
		if keepsAlive(pass, body) {
			return
		}
		for _, u := range unsafePointerToUintptr(pass, body) {
			pass.Reportf(u.Pos(),
				"Go pointer passed to ffi call as uintptr without keeping it alive; "+
					"the GC may move or free it during the call — add runtime.KeepAlive, "+
					"pin it with runtime.Pinner, or use C-allocated memory")
		}
	})
	return nil, nil
}

// callsFFI reports whether body contains a call to an exported ffi.Call* function.
func callsFFI(pass *analysis.Pass, body ast.Node) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isFFICall(pass, call) {
			found = true
		}
		return !found
	})
	return found
}

// isFFICall reports whether call invokes an exported function in the ffi package.
func isFFICall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return false
	}
	if fn.Pkg().Path() != ffiPkgPath {
		return false
	}
	// All exported entry points are named Call... (CallN, Call0Float32, ...).
	name := fn.Name()
	return len(name) >= 4 && name[:4] == "Call"
}

// unsafePointerToUintptr returns every uintptr(unsafe.Pointer(...)) conversion
// reachable from node, so that ptr-to-uintptr launderings anywhere in a function
// body (typically an assignment into the ints array) are found.
func unsafePointerToUintptr(pass *analysis.Pass, node ast.Node) []ast.Expr {
	var found []ast.Expr
	ast.Inspect(node, func(n ast.Node) bool {
		conv, ok := n.(*ast.CallExpr)
		if !ok || len(conv.Args) != 1 {
			return true
		}
		if !isBuiltinConversionTo(pass, conv, "uintptr") {
			return true
		}
		if containsUnsafePointer(pass, conv.Args[0]) {
			found = append(found, conv)
		}
		return true
	})
	return found
}

// containsUnsafePointer reports whether expr is (or wraps) a value of type
// unsafe.Pointer — the inner operand of a uintptr(unsafe.Pointer(x)) laundering.
func containsUnsafePointer(pass *analysis.Pass, expr ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(expr)
	if t == nil {
		return false
	}
	return isUnsafePointer(t)
}

// isBuiltinConversionTo reports whether call is a conversion to the named builtin
// type (e.g. uintptr), as opposed to a same-named function call.
func isBuiltinConversionTo(pass *analysis.Pass, call *ast.CallExpr, name string) bool {
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return false
	}
	tn, ok := pass.TypesInfo.Uses[id].(*types.TypeName)
	if !ok {
		return false
	}
	basic, ok := tn.Type().(*types.Basic)
	return ok && basic.Name() == name
}

func isUnsafePointer(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Kind() == types.UnsafePointer
}

// keepsAlive reports whether body contains a runtime.KeepAlive call or pins a
// runtime.Pinner. This is a coarse, function-scoped escape: if the author took any
// liveness precaution in the function, ffivet trusts it rather than second-guess
// which pointer it covers.
func keepsAlive(pass *analysis.Pass, body ast.Node) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		obj := pass.TypesInfo.Uses[sel.Sel]
		switch o := obj.(type) {
		case *types.Func:
			// runtime.KeepAlive(x)
			if o.Pkg() != nil && o.Pkg().Path() == "runtime" && o.Name() == "KeepAlive" {
				found = true
			}
			// (*runtime.Pinner).Pin(x)
			if o.Name() == "Pin" && recvIsPinner(o) {
				found = true
			}
		}
		return !found
	})
	return found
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

func imports(pkg *types.Package, path string) bool {
	for _, imp := range pkg.Imports() {
		if imp.Path() == path {
			return true
		}
	}
	return false
}
