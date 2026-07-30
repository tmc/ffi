// Package strict exercises ffivet -require-pinner: a bare runtime.KeepAlive no
// longer discharges a laundering (KeepAlive guards liveness, not movement — see
// the ffi package's noescape probe test), so KeepAlive-only sites are flagged
// with the strict message; runtime.Pinner and in-argument-list pinning stay
// clean. Checked with -funcs Call1 -target-pins -require-pinner (target-pins on
// to prove strict mode composes with the argument-list discharge).
package strict

import (
	"runtime"
	"unsafe"
)

// Call1 is a pinning entry point, as in the ejected fixture.
//
//go:uintptrescapes
func Call1(a1 uintptr) uintptr { return a1 }

// keepAliveOnly: off-argument launder discharged only by a bare KeepAlive. Clean
// in default mode; flagged in strict mode (movement-unsound for a stack-resident
// buffer).
func keepAliveOnly(p *byte) {
	u := uintptr(unsafe.Pointer(p)) // want `discharged only by runtime.KeepAlive`
	Call1(u)
	runtime.KeepAlive(p)
}

// deferKeepAliveOnly: a deferred KeepAlive is still liveness-only. Flagged in
// strict mode.
func deferKeepAliveOnly(p *byte) {
	defer runtime.KeepAlive(p)
	u := uintptr(unsafe.Pointer(p)) // want `discharged only by runtime.KeepAlive`
	Call1(u)
}

// pinnerOK: discharged by runtime.Pinner — movement-sound. Clean in both modes.
func pinnerOK(p *byte) {
	var pin runtime.Pinner
	pin.Pin(p)
	u := uintptr(unsafe.Pointer(p))
	Call1(u)
	pin.Unpin()
}

// inArgListOK: conversion in Call1's argument list — Call1 pins it. Clean in both
// modes; strict mode must not demand a Pinner for a target-pinned laundering.
func inArgListOK(p *byte) {
	Call1(uintptr(unsafe.Pointer(p)))
}

// enclosingEscapesNotEnough: //go:uintptrescapes on the enclosing function acts
// at calls TO it, not on the calls it makes, so this body's unguarded laundering
// is flagged — with the ordinary leak message, in both modes.
//
//go:uintptrescapes
func enclosingEscapesNotEnough(p *byte) {
	u := uintptr(unsafe.Pointer(p)) // want `without keeping it alive`
	Call1(u)
}

// uncoveredStillBad: no guard at all — flagged in both modes, with the ordinary
// leak message rather than the strict one, so a real leak is not misread as a
// strict-mode finding.
func uncoveredStillBad(p *byte) {
	u := uintptr(unsafe.Pointer(p)) // want `without keeping it alive`
	Call1(u)
}

// pkgLevelFuncLit: a function literal in a package-level var initializer, not
// nested in any declaration. The traversal must reach it — an FFI callback
// registered at init is written exactly this way, and a traversal that only
// descends from FuncDecls would skip the whole category silently.
var pkgLevelFuncLit = func(p *byte) {
	u := uintptr(unsafe.Pointer(p)) // want `without keeping it alive`
	Call1(u)
}
