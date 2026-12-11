module github.com/tmc/ffi/cmd/ffi-eject

go 1.25.0

retract (
	[v0.1.0, v0.1.1] // merged into root module github.com/tmc/ffi v0.2.0
)

require github.com/tmc/ffi v0.1.0
