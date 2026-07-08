// ffivet lives in its own module so its golang.org/x/tools dependency does not
// reach consumers of github.com/tmc/ffi. Install with:
//
//	go install github.com/tmc/ffi/cmd/ffivet@latest
module github.com/tmc/ffi/cmd/ffivet

go 1.25.0

require golang.org/x/tools v0.47.0

require (
	golang.org/x/mod v0.37.0 // indirect
	golang.org/x/sync v0.21.0 // indirect
)
