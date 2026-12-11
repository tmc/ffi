// ffi-gen is a standalone code generator with no dependencies beyond the standard
// library. Install with:
//
//	go install github.com/tmc/ffi/cmd/ffi-gen@latest
module github.com/tmc/ffi/cmd/ffi-gen

go 1.25.0

retract (
	[v0.1.0, v0.1.1] // merged into root module github.com/tmc/ffi v0.2.0
)
