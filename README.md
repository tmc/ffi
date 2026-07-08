# ffi

[![Go Reference](https://pkg.go.dev/badge/github.com/tmc/ffi.svg)](https://pkg.go.dev/github.com/tmc/ffi)

Zero-allocation, ABI-correct C calls — including mixed integer/float signatures —
against an **unmodified** [`github.com/ebitengine/purego`](https://github.com/ebitengine/purego).
No forked purego, no `replace` directive.

## Why

purego's exported `SyscallN` passes every argument through the integer register
file, so it cannot correctly call a C function that takes floating-point arguments
in FP registers — the common case for math libraries. `ffi.CallN` fixes that by
placing integer and floating-point arguments in separate register files, matching
the platform C ABI, while allocating nothing per call.

## Usage

```go
import (
	"math"

	"github.com/ebitengine/purego"
	"github.com/tmc/ffi"
)

h, _ := purego.Dlopen("libm.so.6", purego.RTLD_NOW|purego.RTLD_GLOBAL)
powf, _ := purego.Dlsym(h, "powf") // float powf(float, float)

// powf(2, 10) == 1024
var ints [ffi.MaxArgs]uintptr
var floats [8]uintptr
floats[0] = uintptr(math.Float32bits(2))
floats[1] = uintptr(math.Float32bits(10))
_, _, rf1 := ffi.CallNFloat(powf, &ints, &floats, 0)
result := math.Float32frombits(uint32(rf1)) // 1024
```

A C function's floating-point result comes back in an FP register, so use
`CallNFloat` (which returns the FP result lane) for float-returning functions and
`CallN` for integer-returning ones. For a trailing-float signature there are thin
conveniences: `Call0Float32`, `Call0Float64`, `Call4Float32`, `Call8Float32`.
Generated hot paths can call `CallN`/`CallNFloat` directly with inline fixed arrays
and stay allocation-free.

## How it works

`CallN` reaches purego's C-call trampoline via `//go:linkname`
(`runtime.cgocall` + `github.com/ebitengine/purego.syscallXABI0`) but supplies its
**own** argument buffer and `sync.Pool`, so it never touches purego's internal
pool (whose entries are typed to purego's own unexported `syscallArgs`).

## Keeping pointer arguments alive

`CallN` takes C-pointer arguments as bare `uintptr`. The garbage collector does
**not** treat a `uintptr` as a reference, so if a Go object's only live reference
is a `uintptr(unsafe.Pointer(x))` argument, the GC may move or free it *during*
the call and the C function will dereference freed or relocated memory. When you
pass a pointer into Go-allocated memory, keep it alive for the whole call:

```go
buf := make([]byte, n)
ints[0] = uintptr(unsafe.Pointer(&buf[0]))
r1, _, _ := ffi.CallN(fn, &ints, &floats, 0)
runtime.KeepAlive(buf) // or pin buf with a runtime.Pinner across the call
```

Pointers into C-allocated memory (from `malloc`, `Dlsym`, etc.) need no such care.

### ffivet

`cmd/ffivet` is a `go vet` analyzer that flags this mistake at build time —
a `uintptr(unsafe.Pointer(...))` flowing into an `ffi` call in a function that
takes no liveness precaution:

    go install github.com/tmc/ffi/cmd/ffivet@latest
    go vet -vettool=$(which ffivet) ./...

It lives in its own module so its `golang.org/x/tools` dependency does not reach
consumers of `github.com/tmc/ffi`. It is a lint, not a proof: it catches the
common hand-written case but does not follow pointers laundered through other
functions, so a clean run means "no obvious violation," not "provably safe."

## Stability / coupling

This package is coupled to two purego internals with **no compatibility
guarantee**:

- the `syscallArgs` struct layout (read by purego's assembly by field offset), and
- the `syscallXABI0` trampoline contract.

It is therefore **pinned to an exact purego version** (see `go.mod`), and
`abi_guard_test.go` fails loudly on drift (struct size, field offsets, pool
recycle, ABI result). Bump the pinned version deliberately and re-run the guard
suite.

`syscallXABI0` and the `syscallArgs` layout have been stable since
ebitengine/purego#431 (v0.11.0-alpha.2), but the funnel's pool contract changed
within the v0.11 alpha series (#452 removed the pool, #457 restored it and fixed a
recycle-aliasing bug), which is why the coupling is versioned rather than treated
as a stable API.

The pin is a `go.mod` *minimum*, not a lock: under minimal version selection a
consumer whose module graph requires a newer purego will build against that newer
version, and the guard tests — which run here, not in downstream builds — will not
catch a layout change. Downstream consumers that care should run this module's
guard suite against their selected purego version in their own CI.

## Testing — run BOTH CGO modes

The `syscallXABI0` trampoline address is the same in both CGO modes (it is fixed
at link time by a `DATA` directive in purego's per-arch assembly). What differs is
the runtime/fakecgo thread bootstrap that `runtime.cgocall` relies on. Because
consumers may build either way, CI must exercise both:

    CGO_ENABLED=1 go test ./...
    CGO_ENABLED=0 go test ./...

## Supported platforms

darwin, freebsd, linux, netbsd on amd64 and arm64.

Not supported: Windows, 386, arm, ppc64le. loong64, riscv64, and s390x are
deliberately excluded: their `float32` argument encoding differs (big-endian
high-half on s390x; NaN-boxing on loong64/riscv64) and is not yet handled or
tested here, so a `float32` call would silently miscompute.
