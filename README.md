# ffi

[![Go Reference](https://pkg.go.dev/badge/github.com/tmc/ffi.svg)](https://pkg.go.dev/github.com/tmc/ffi)

`ffi` makes ABI-correct C calls from Go — including mixed integer and
floating-point signatures — without per-call heap allocations in the steady
state. On Unix and windows/arm64 it uses an unmodified
[`github.com/ebitengine/purego`](https://github.com/ebitengine/purego); on
windows/amd64 it uses the standard library's `syscall.SyscallN`.

purego's exported `SyscallN` passes all arguments through integer registers, so
it cannot call C functions that take floating-point arguments in FP registers.
`ffi` places each argument in the integer or floating-point register file the
platform C ABI requires, using a pooled argument block.

## Usage

`Call` and `CallFloat` pass positional arguments in a `[ffi.MaxArgs]uintptr`
array with a bitmask marking floating-point positions:

```go
h, err := ffi.Open("libm.so.6") // or "/usr/lib/libSystem.B.dylib", "ucrtbase.dll"
if err != nil {
	log.Fatal(err)
}
defer ffi.Close(h)

powf, err := ffi.Sym(h, "powf") // float powf(float, float)
if err != nil {
	log.Fatal(err)
}

var args [ffi.MaxArgs]uintptr
args[0] = uintptr(math.Float32bits(2))
args[1] = uintptr(math.Float32bits(10))
_, rf1 := ffi.CallFloat(powf, 2, &args, 0b11)
result := math.Float32frombits(uint32(rf1)) // 1024
```

Additional entry points (see [Go Reference](https://pkg.go.dev/github.com/tmc/ffi)):

- **`Load` / `Library`**: candidate search with symlink deduplication,
  `CandidateError`, and Linux `ErrNoexec` detection.
- **`CallWidths` / `CallFloatWidths`**: specify 2-bit argument widths
  (`Width1`/`Width2`/`Width4`/`Width8`) for narrow stack arguments past the 8th
  integer register on darwin/arm64.
- **`RegisterFunc`**: local struct-by-value marshaler on darwin/arm64,
  linux/arm64, and System V amd64 (avoids purego's struct-placement bugs).
- **`Register` / `RegisterLib` / `NewCallback`**: thin pass-throughs to purego's
  reflective API for callbacks and other rich signatures (allocates per call).

## Pointer safety

`Call` takes C pointers as bare `uintptr`, which the garbage collector does not
trace. Pin any pointer into Go-allocated memory for the duration of the call:

```go
var p runtime.Pinner
p.Pin(&buf[0])
defer p.Unpin()
args[0] = uintptr(unsafe.Pointer(&buf[0]))
ffi.Call(fn, 1, &args, 0)
```

A post-call `runtime.KeepAlive` is not sufficient on its own: it prevents
reclamation, not stack relocation. Generated `calls/` wrappers carry
`//go:uintptrescapes` and pin arguments converted at the call site.

`Close` invalidates every symbol address resolved from that handle; calling a
stale address crashes with no Go diagnostic.

## Tools

Each command is a nested module so tool dependencies (such as
`golang.org/x/tools`) never enter the root module's dependency graph. Run them
with `go -C cmd/<tool> run .` rather than `go run ./cmd/<tool>`.

- **`cmd/ffi-eject`**: ejects a self-contained copy of the bridge into a
  consumer's `internal/` package (the recommended consumption model), with
  provenance headers, conformance tests (`ffitest`), and `-verify` drift checks.

  | mode | `CGO_ENABLED` | drops purego? | inbound callbacks |
  | --- | --- | --- | --- |
  | `linkname` (default) | `0`, `1` | no (exact-version gate) | `purego.NewCallback` |
  | `inline -prefix p_` | `1` | yes | `-with-callbacks` |
  | `inline -prefix p_ -with-fakecgo` | `0`, `1` | yes | `-with-callbacks` |

  Optional tiers: `-with-loader`, `-with-register`, `-with-wrappers`,
  `-with-errno` (inline-only Linux `CallErrno`), `-target GOOS/GOARCH,...`,
  `-patch DIR`.

  ```sh
  go -C cmd/ffi-eject run . -src . -mod ../consumer -o ../consumer/internal/ffi -pkg ffi
  ```

- **`cmd/ffi-gen`**: generates typed Go wrappers over `Call`/`CallFloat` from a
  signature spec or a C header (via `clang`).

  ```sh
  go install github.com/tmc/ffi/cmd/ffi-gen@latest
  ffi-gen -pkg mymath -header /usr/include/math.h -symbols powf,ldexp -o math.go
  ```

- **`cmd/ffi-callgen`**: generates generic positional `Call<N>` wrappers with
  `//go:uintptrescapes` from a pattern JSON (invoked by `ffi-eject -with-wrappers`).

- **`cmd/ffivet`**: `go vet` analyzer that flags Go pointers converted to
  `uintptr` for `ffi` calls without a `runtime.Pinner` guard. Waive intentional
  cases in place with `//ffivet:ignore <reason>`.

  ```sh
  go install github.com/tmc/ffi/cmd/ffivet@latest
  go vet -vettool=$(which ffivet) ./...
  ```

## Purego coupling

`ffi` depends on purego's unexported `syscallArgs` layout and `syscallXABI0`
trampoline, which have no upstream compatibility guarantee. `go.mod` pins the
verified purego version, `abi_layout_test.go` and `ffitest/abi_guard_test.go`
fail loudly on layout drift, and ejected `linkname` copies emit
`purego_version_gate.go` to check `debug.ReadBuildInfo` at package `init`.

## Supported platforms

- **Supported**: darwin, freebsd, linux, netbsd, windows on amd64 and arm64.
- **Not supported**: 386, arm, ppc64le, loong64, riscv64, s390x.
- **errno (`r3`)**: captured on darwin (narrowed to 32-bit C `int`); `0` on
  other Unixes (use `ffi-eject -with-errno` for `CallErrno` on Linux);
  unavailable on windows/arm64.

## Testing

Run both CGO modes (the trampoline is identical, but the `runtime.cgocall`
bootstrap differs):

```sh
CGO_ENABLED=1 go test ./...
CGO_ENABLED=0 go test ./...
```

Cross-testing from darwin/arm64:

```sh
# darwin/amd64 under Rosetta
GOARCH=amd64 go test -c -o "$TMPDIR/ffitest.test" ./ffitest
(cd ffitest && "$TMPDIR/ffitest.test")

# linux/arm64 in Docker (requires docker / colima)
PATH=$PWD/scripts:$PATH GOOS=linux GOARCH=arm64 go test ./...
```

## Releasing ffi-eject

Once the root module's `v0.1.0` tag is available, drop the local `replace` in
`cmd/ffi-eject` and tag it separately:

```sh
cd cmd/ffi-eject
GOWORK=off go mod edit -dropreplace=github.com/tmc/ffi
GOWORK=off go get github.com/tmc/ffi@v0.1.0
GOWORK=off go mod tidy
go test ./... && go vet ./...
```

Commit the module update, then tag that commit `cmd/ffi-eject/v0.1.0`.
