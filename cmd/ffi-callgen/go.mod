// ffi-callgen is a standalone code generator with no dependencies beyond the
// standard library. It emits the github.com/tmc/ffi/calls package. Run it with:
//
//	go generate ./calls
module github.com/tmc/ffi/cmd/ffi-callgen

go 1.25.0

retract (
	[v0.1.0, v0.1.1] // merged into root module github.com/tmc/ffi v0.2.0
)
