// Package variadicforwarder is a self-contained ffivet testdata fixture modeling
// the mlx-go mlxcext ObjC bridge's variadic slice-copy forwarder. This is a shape
// the direct-launder / //go:noescape-forwarder / C-handle fixtures do NOT model:
// an entry point that takes ...uintptr, COPIES the args into a make()'d slice, and
// forwards the spread to a pinning SyscallN. The pin does NOT transfer to the
// caller's &goThing because (a) msgSend is not //go:uintptrescapes so the caller's
// unsafe.Pointer→uintptr conversion isn't pinned in msgSend's frame, and (b) the
// slice copy + variadic spread severs provenance — the M3 forwarded-uintptr trap
// through a variadic copy.
//
// Run: ffivet -pkg <this> -funcs msgSend -target-pins=false
// (msgSend is the forwarder entry point; it does NOT pin, so the caller must
// KeepAlive the backing object across the call.)
//
// Adapted BYTE-FAITHFULLY from real mlx-go source:
//   - forwarder    : internal/mlxcext/coreml_predict_darwin.go:140-146 (msgSend)
//   - sole-ref site : internal/mlxcext/coreml_predict_darwin.go:150-153 (nsString)
//   - out-param site: internal/mlxcext/coreml_predict_cached_darwin.go:144-148
//
// SyscallN modeled as a local //go:uintptrescapes func (matches upstream
// ebitengine/purego@v0.11.0-alpha.6 syscall.go:62 — it DOES pin its own arg list,
// which is exactly why the DIRECT-SyscallN sites are clean under -target-pins=true
// and why only the msgSend-forwarder path loses the pin).
package variadicforwarder

import (
	"runtime"
	"unsafe"
)

// SyscallN models purego.SyscallN: it carries //go:uintptrescapes, so a pointer
// converted to uintptr IN ITS OWN arg list is pinned for the call. Crucially, that
// does NOT reach a uintptr the caller laundered and passed variadically into a
// non-directive forwarder (msgSend) — the forwarder's frame + slice copy sits
// between the conversion and this call.
//
//go:uintptrescapes
func SyscallN(fn uintptr, args ...uintptr) (r1, r2, err uintptr)

var symObjcMsgSend uintptr

// ---------------------------------------------------------------------------
// The forwarder. NOT //go:uintptrescapes, NOT //go:noescape. Run ffivet with
// -funcs msgSend -target-pins=false: msgSend does not pin, so its callers that
// launder a Go pointer into it must KeepAlive the backing object.
// ---------------------------------------------------------------------------

func msgSend(recv uintptr, sel uintptr, args ...uintptr) uintptr {
	allArgs := make([]uintptr, 0, 2+len(args))
	allArgs = append(allArgs, recv, sel)
	allArgs = append(allArgs, args...) // <-- caller's laundered uintptr is COPIED here; provenance severed
	ret, _, _ := SyscallN(symObjcMsgSend, allArgs...)
	return ret
}

// ---------------------------------------------------------------------------
// F1 — SOLE-REFERENCE input data (NEGATIVE; ffivet MUST flag). From nsString.
//
// cstr is a fresh []byte; &cstr[0] is laundered into msgSend and cstr is DROPPED
// at the return — its sole reference during the ObjC call is the bare uintptr
// behind msgSend's frame + the allArgs copy. No KeepAlive. This is the genuinely
// dangerous shape (same class as Slice2DBroken).
// ---------------------------------------------------------------------------

func nsStringBroken(clsNSString, sel uintptr, s string) uintptr {
	cstr := append([]byte(s), 0)
	return msgSend(clsNSString, sel, uintptr(unsafe.Pointer(&cstr[0]))) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
}

// ---------------------------------------------------------------------------
// F2 — OUT-PARAM read-immediately-after (ffivet flags; correct-conservative).
//
// predErr is a stack-local uintptr the ObjC runtime writes into, READ on the very
// next line. In practice the compiler keeps it live across the call, so this is
// low real-risk — but ffivet cannot prove the immediacy through the variadic copy,
// so it flags. That's the correct-conservative verdict (a KeepAlive makes it
// provably safe and silences the flag).
// ---------------------------------------------------------------------------

func predictOutParamNoKeepAlive(model, sel, provider uintptr) (uintptr, bool) {
	var predErr uintptr
	result := msgSend(model, sel, provider, uintptr(unsafe.Pointer(&predErr))) // want `Go pointer passed to ffi call as uintptr without keeping it alive`
	if result == 0 || predErr != 0 {
		return 0, false
	}
	return result, true
}

// ---------------------------------------------------------------------------
// F3 — CORRECT caller (POSITIVE guard; ffivet must NOT flag). The fix for F1/F2.
//
// runtime.KeepAlive(&cstr) after the call discharges the obligation: the backing
// []byte is provably live across msgSend→SyscallN. This is the shape #35's fix
// installs at the real mlxcext launder sites.
// ---------------------------------------------------------------------------

func nsStringFixed(clsNSString, sel uintptr, s string) uintptr {
	cstr := append([]byte(s), 0)
	ret := msgSend(clsNSString, sel, uintptr(unsafe.Pointer(&cstr[0])))
	runtime.KeepAlive(&cstr) // <-- the pin. ffivet satisfied; no diagnostic.
	return ret
}

// ---------------------------------------------------------------------------
// F4 — false-positive traps (ffivet must NOT flag). Same run.
//
// Non-pointer uintptrs (handles, selectors, class refs) forwarded through msgSend
// never alias a Go pointer. recv/sel/provider are opaque ObjC handles.
// ---------------------------------------------------------------------------

func nonPointerForward(recv, sel, handle uintptr) uintptr {
	return msgSend(recv, sel, handle) // no diagnostic: all opaque ObjC handles, no Go-pointer alias
}
