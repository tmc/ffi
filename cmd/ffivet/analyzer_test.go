package main

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

// TestAnalyzerPermissive checks -require-pinner=false, the migration path that
// still accepts a bare post-call runtime.KeepAlive as a discharge. Pinner is the
// default; this exercises the escape hatch consumers use while converting existing
// call sites, so the older behavior cannot rot.
func TestAnalyzerPermissive(t *testing.T) {
	defer setFlags(defaultPkgPath, defaultFuncs, false, false, false)()
	analysistest.Run(t, analysistest.TestData(), analyzer, "callsites")
}

// TestAnalyzerRetargeted checks the -pkg / -funcs / -target-pins configuration: the
// same analyzer, pointed at a downstream copy of the funnel whose entry points carry
// //go:uintptrescapes, must accept a conversion written directly as a target-call
// argument (the callee pins it) while still flagging a pointer laundered to a local
// or hidden behind a detour, which the callee's directive cannot see.
func TestAnalyzerRetargeted(t *testing.T) {
	defer setFlags("ejected", "Call1,Call2", true, false, false)()
	analysistest.Run(t, analysistest.TestData(), analyzer, "ejected")
}

// TestAnalyzerEjectedFunnelByDefault checks the case that matters most in practice:
// an ejected copy, analyzed with no flags at all.
//
// The default -pkg is github.com/tmc/ffi, which an ejected tree never imports, so
// every package in one was skipped and ffivet exited 0 having examined nothing. The
// consumer saw a clean report from a safety tool that had not looked at anything.
//
// setFlags is deliberately called with the defaults rather than skipped, so the test
// still restores whatever a previously-run test left behind.
func TestAnalyzerEjectedFunnelByDefault(t *testing.T) {
	defer setFlags(defaultPkgPath, defaultFuncs, false, true, false)()
	analysistest.Run(t, analysistest.TestData(), analyzer, "ejectedfunnel")
}

// TestAnalyzerStrict checks -require-pinner: a bare runtime.KeepAlive no longer
// discharges a laundering (liveness only, not movement), so KeepAlive-only sites
// are flagged with the strict message; Pinner and in-argument-list pins stay
// clean, and an uncovered leak keeps the ordinary message.
func TestAnalyzerStrict(t *testing.T) {
	defer setFlags("strict", "Call1", true, true, false)()
	analysistest.Run(t, analysistest.TestData(), analyzer, "strict")
}

// TestAnalyzerForwarder checks the mlx-go //go:noescape-forwarder shapes: pointed at
// a non-pinning forwarder (-funcs FastSliceU -target-pins=false), a caller that keeps
// its buffers alive is clean and one that does not is flagged per laundering.
func TestAnalyzerForwarder(t *testing.T) {
	defer setFlags("forwarder", "FastSliceU", false, false, false)()
	analysistest.Run(t, analysistest.TestData(), analyzer, "forwarder")
}

// TestAnalyzerVariadicForwarder checks the variadic slice-copy forwarder shape: an
// entry point taking ...uintptr that copies into a slice and forwards to a pinning
// SyscallN. The pin does not transfer to a caller that launders a Go pointer through
// the forwarder, so a caller without a KeepAlive must be flagged.
func TestAnalyzerVariadicForwarder(t *testing.T) {
	defer setFlags("variadicforwarder", "msgSend", false, false, false)()
	analysistest.Run(t, analysistest.TestData(), analyzer, "variadicforwarder")
}

// TestAnalyzerEmptySlice checks -check-empty-slice: flags slice index expressions &s[0]
// lacking a dominating length check.
func TestAnalyzerEmptySlice(t *testing.T) {
	defer setFlags("emptyslice", "Call1", true, true, true)()
	analysistest.Run(t, analysistest.TestData(), analyzer, "emptyslice")
}

// TestAnalyzerIgnoreDirective checks //ffivet:ignore: it suppresses on its own line
// and the next, it does not leak further, it requires a reason, and prose mentioning
// its name does not count.
func TestAnalyzerIgnoreDirective(t *testing.T) {
	defer setFlags("ignoredirective", "Call1", false, false, false)()
	analysistest.Run(t, analysistest.TestData(), analyzer, "ignoredirective")
}

// TestAnalyzerOpaqueArgs checks -opaque-args: the audit mode that reports ffi-call
// uintptr arguments whose provenance is in another frame.
//
// The gap it closes was found by review of tmc/apple, not by this suite: objc
// launders in tryFastArgs and calls in fastSend, three frames apart through a slice
// element, so every existing check passed and ffivet exited 0 having examined none
// of the call sites. A safety tool reporting clean because it never looked is the
// same defect TestAnalyzerEjectedFunnelByDefault exists for, reached by a different
// route.
//
// The fixture's controls carry the weight here: an in-frame Pinner-discharged
// laundering, a handle conversion, a field selector and a local must all stay
// silent, or the flag reports every call site and says nothing.
func TestAnalyzerOpaqueArgs(t *testing.T) {
	defer setFlags("opaqueargs", "msgSend1,msgSend2,asyncF", false, false, false)()
	prev := opaqueArgs
	opaqueArgs = true
	defer func() { opaqueArgs = prev }()
	analysistest.Run(t, analysistest.TestData(), analyzer, "opaqueargs")
}

// TestAnalyzerOpaqueArgsOffIsSilent is the negative control for the flag itself:
// the same fixture with -opaque-args off must produce no diagnostics at all. That
// is what makes the reports above a property of the flag rather than of the
// fixture, and it pins the false negative — every one of those call sites is
// invisible to the default configuration.
func TestAnalyzerOpaqueArgsOffIsSilent(t *testing.T) {
	defer setFlags("opaqueargs", "msgSend1,msgSend2,asyncF", false, false, false)()
	prev := opaqueArgs
	opaqueArgs = false
	defer func() { opaqueArgs = prev }()
	analysistest.Run(t, analysistest.TestData(), analyzer, "opaqueargsoff")
}

// setFlags overrides the analyzer's flag-backed globals for a test and returns a
// function that restores them.
func setFlags(pkg, funcs string, pins, pinner, empty bool) func() {
	prevPkg, prevFuncs, prevPins, prevPinner, prevCheckEmpty := pkgPath, funcNames, targetPins, requirePinner, checkEmpty
	pkgPath, funcNames, targetPins, requirePinner, checkEmpty = pkg, funcs, pins, pinner, empty
	return func() {
		pkgPath, funcNames, targetPins, requirePinner, checkEmpty = prevPkg, prevFuncs, prevPins, prevPinner, prevCheckEmpty
	}
}
