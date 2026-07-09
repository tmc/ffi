package main

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), analyzer, "callsites")
}

// TestAnalyzerRetargeted checks the -pkg / -funcs / -target-pins configuration: the
// same analyzer, pointed at a downstream copy of the funnel whose entry points carry
// //go:uintptrescapes, must recognize those targets as pinning and flag nothing.
func TestAnalyzerRetargeted(t *testing.T) {
	defer setFlags("ejected", "Call1,Call2", true)()
	analysistest.Run(t, analysistest.TestData(), analyzer, "ejected")
}

// TestAnalyzerForwarder checks the mlx-go //go:noescape-forwarder shapes: pointed at
// a non-pinning forwarder (-funcs FastSliceU -target-pins=false), a caller that keeps
// its buffers alive is clean and one that does not is flagged per laundering.
func TestAnalyzerForwarder(t *testing.T) {
	defer setFlags("forwarder", "FastSliceU", false)()
	analysistest.Run(t, analysistest.TestData(), analyzer, "forwarder")
}

// setFlags overrides the analyzer's flag-backed globals for a test and returns a
// function that restores them.
func setFlags(pkg, funcs string, pins bool) func() {
	prevPkg, prevFuncs, prevPins := pkgPath, funcNames, targetPins
	pkgPath, funcNames, targetPins = pkg, funcs, pins
	return func() { pkgPath, funcNames, targetPins = prevPkg, prevFuncs, prevPins }
}
