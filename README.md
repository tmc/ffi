# ffi

[![Go Reference](https://pkg.go.dev/badge/github.com/tmc/ffi.svg)](https://pkg.go.dev/github.com/tmc/ffi)

ABI-correct C calls — including mixed integer/float signatures — allocation-free in the
steady state (the per-call argument block is pooled).
On most platforms it uses an **unmodified**
[`github.com/ebitengine/purego`](https://github.com/ebitengine/purego) (no fork, no
`replace` directive); on windows/amd64 it uses the standard library's
`syscall.SyscallN`.

## Why

purego's exported `SyscallN` passes every argument through the integer register
file, so it cannot correctly call a C function that takes floating-point arguments
in FP registers — the common case for math libraries. `ffi` fixes that by placing
each argument in the integer or floating-point register file the platform C ABI
requires, while allocating nothing per call.

## Usage

`Call` is the portable entry point. Arguments are passed positionally in a fixed
array; a bitmask marks which positions are floating-point. `CallFloat` also returns
the floating-point result.

```go
import (
	"math"
	"runtime"

	"github.com/tmc/ffi"
)

// The loader is cross-platform; the library name is not.
var libm string
switch runtime.GOOS {
case "darwin":
	libm = "/usr/lib/libSystem.B.dylib" // libm is part of libSystem
case "windows":
	libm = "ucrtbase.dll"
default:
	libm = "libm.so.6"
}
h, _ := ffi.Open(libm)
powf, _ := ffi.Sym(h, "powf")     // float powf(float, float)
defer ffi.Close(h)

// powf(2, 10) == 1024
var args [ffi.MaxArgs]uintptr
args[0] = uintptr(math.Float32bits(2))
args[1] = uintptr(math.Float32bits(10))
const floatMask = 0b11 // positions 0 and 1 are floats
_, rf1 := ffi.CallFloat(powf, 2, &args, floatMask)
result := math.Float32frombits(uint32(rf1)) // 1024
```

`CallWidths` and `CallFloatWidths` also take each argument's size, 2 bits per
position (`ffi.Width8`, the zero value, or `Width1`, `Width2`, `Width4`). Only
darwin/arm64 needs them: Apple's arm64 ABI packs arguments past the eighth integer
register at their natural size on the stack, so a narrow argument there, such as
`cublasSgemm`'s `int lda`, moves every later stack argument unless its width is
given. The other platforms give every stack argument an 8-byte slot and ignore
the widths.

```go
// f(int64 ×8, int32 x, int8 y): x and y are on the stack.
const widths = ffi.Width4<<(2*8) | ffi.Width1<<(2*9)
r1, _, _ := ffi.CallWidths(fn, 10, &args, 0, widths)
```

`Open`/`Sym`/`Close` are a thin cross-platform loader (purego's `Dlopen`/`Dlsym` on
Unix, `LoadLibrary`/`GetProcAddress` on Windows) so the same code loads symbols on
every platform. You can still use purego's loader directly on Unix if you prefer.

`Close` invalidates every address `Sym` resolved from that handle. `Call` cannot
detect it — a stale address is non-zero, so it is called like any other and the
process jumps into memory it no longer owns, with no Go-level diagnostic. Unload a
library only when no call through it can still happen. Most programs load once and
never close, which is why this is a documented contract rather than a check.

Use `CallFloat` for float-returning functions and `Call` for integer-returning
ones. Both take arguments positionally in a fixed array with a float-position mask,
which is the single shape that expresses every supported ABI (including the
positional Win64 convention).

### Typed wrappers with ffi-gen

`ffi-gen` builds typed wrappers for a *specific* C API from a spec or a C header. For
the generic positional `Call<N>` wrapper set — the one `ffi-eject -with-wrappers`
emits for an ejected copy — see [Consuming ffi](#consuming-ffi) and `cmd/ffi-callgen`.

Writing the array and mask by hand is easy to get wrong (a misplaced
`math.Float32bits` or mask bit silently miscalls). `cmd/ffi-gen` generates typed
wrappers from a small spec so callers pass real Go types:

    go install github.com/tmc/ffi/cmd/ffi-gen@latest

```
# math.spec
Powf(x, y float32) float32
Ldexp(x float64, n int) float64
```

    ffi-gen -pkg mymath -o wrappers.go math.spec

generates, for each line, a wrapper like:

```go
func Powf(fn uintptr, x, y float32) float32 {
	var args [ffi.MaxArgs]uintptr
	args[0] = uintptr(math.Float32bits(x))
	args[1] = uintptr(math.Float32bits(y))
	_, rf1 := ffi.CallFloat(fn, 2, &args, 3)
	return math.Float32frombits(uint32(rf1))
}
```

A signature with an integer narrower than 8 bytes calls `CallWidths` or
`CallFloatWidths` with a constant widths mask, so its stack arguments are laid out
correctly on darwin/arm64:

```go
// Tail(a1, a2, a3, a4, a5, a6, a7, a8 int64, x int32, y uint8) int64
r1, _, _ := ffi.CallWidths(fn, 10, &args, 0, ffi.Width4<<(2*8)|ffi.Width1<<(2*9))
```

Pass pointers and structs as `uintptr`. ffi-gen is fail-closed: it refuses a
signature it cannot express (more than 8 floating-point arguments, or an
unsupported type) rather than emit a wrapper that miscalls.

Instead of writing a spec by hand, point ffi-gen at the library's own C header
and it derives the signatures from clang's AST (clang must be on `PATH`):

    ffi-gen -pkg libm -header /usr/include/math.h -symbols powf,ldexp -o m.go

Only functions declared in that header (not ones it `#include`s) are generated;
`-symbols` narrows the set and `-I DIR` adds a clang include path (repeatable).
C pointers and arrays become `uintptr` and scalars map by width. A function
ffi-gen cannot express on the positional `Call` path — an unsupported type, or a
struct passed by value — is skipped with a reason on stderr rather than aborting
the whole header; reach for `Register` (below) to call those.

### Rich signatures: structs, callbacks, typed returns

`Call`/`CallFloat` (and the wrappers ffi-gen builds over them) are the
allocation-free steady-state path, but their positional-word shape cannot express a
struct passed *by value*, a C function that calls *back into* Go, or Go-typed
variadic expansion. For those, `Register` binds a real Go function to a C address
using reflection:

```go
type point struct{ X, Y int64 } // must match the C struct's layout
var shift func(p point, dx, dy int64) point
ffi.Register(&shift, sym)          // or ffi.RegisterLib(&shift, handle, "shift")
p := shift(point{3, 4}, 10, 20)    // struct in, struct out

var apply func(cb uintptr, a, b, c int64)
ffi.Register(&apply, applySym)
cb := ffi.NewCallback(func(v int64) { /* called from C */ })
apply(cb, 3, 4, 5)
```

`Register`/`RegisterLib`/`NewCallback` are thin pass-throughs to purego's
*public* `RegisterFunc`/`RegisterLibFunc`/`NewCallback`, so they carry purego's
own compatibility guarantee and sit outside the `abi_guard` coupling. They are a
different performance tier: calls go through reflection and allocate per call,
unlike `Call`'s pooled, allocation-free steady state — reach for them when a rich signature's
correctness matters more than per-call cost, and for `Call`/`CallFloat` on the hot
path. Struct-by-value is
amd64/arm64 only (every target here qualifies); the Go struct must carry the same
field padding as the C struct, since neither purego nor ffi can verify it.

Matching the padding is necessary but not sufficient. purego misplaces the fields
of a struct whose fields are not all the same width on amd64, and passes a struct
holding both an integer and a float in a floating-point register on arm64 outside
darwin; both hand the callee wrong values with no error (ebitengine/purego#520,
#522). Keep struct arguments to uniformly sized fields — the `point` above is
safe — or pass a pointer. `ffitest` has a test for each, skipped on the affected
platform.

## Consuming ffi

Most consumers do **not** import `github.com/tmc/ffi`. They *eject* a copy of the
bridge into their own package with `cmd/ffi-eject` and own it from there. That is the
intended model, not a workaround: the consumer ends up with no dependency on this
module at all, and — in the default `linkname` mode — only a stock, pinned purego.
Seeing no `github.com/tmc/ffi` line in a consumer's `go.mod` is the design working.

    go -C cmd/ffi-eject run . -mode linkname \
      -src <path to this repo> -mod <consumer module dir> \
      -o <consumer>/internal/ffi -pkg ffi \
      -with-wrappers -callgen-config <consumer>/internal/ffi/patterns.json

Note the `go -C cmd/ffi-eject` form. Each command here (`ffivet`, `ffi-eject`,
`ffi-gen`, `ffi-callgen`) is its own nested module, so that `golang.org/x/tools` and
other tool dependencies never reach consumers of the root module. A consequence worth
stating plainly, because it is easy to trip over: **`go run ./cmd/ffi-eject` from the
repository root does not work** — the root module does not contain that package. Use
`go -C cmd/ffi-eject run . …` or `cd cmd/ffi-eject && go run . …`.

### Modes

- **`linkname`** (default) — the ejected bridge keeps its `//go:linkname` to purego's
  trampoline, so the consumer still depends on an unmodified, exactly-pinned purego,
  and gets the zero-alloc funnel plus the generated wrappers. Small footprint, no
  vendored assembly, every architecture purego supports. Because `go.mod` can only
  require a *minimum*, the eject also emits `purego_version_gate.go`, which panics
  at package init if the binary links any purego other than the version the copy
  was ejected against (see [Stability / coupling](#stability--coupling)).
- **`inline`** — additionally vendors purego's `syscallX` trampoline and dlfcn loader
  with symbol prefixing, so the consumer has **no** purego dependency. Requires
  `-prefix` (so the vendored globals cannot collide with a real purego in the same
  binary). `-with-register` adds the local registrar. Loader coexistence
  is tested on Darwin and Linux ARM64; FreeBSD and NetBSD have build coverage
  only. Higher maintenance than `linkname`.

  Inline mode builds under `CGO_ENABLED=1` only, because it does not vendor purego's
  cgo bootstrap; the emitted `vendor_cgo0_stub.go` says so at init. Pass
  `-with-fakecgo` to vendor `internal/fakecgo` as well and lift that restriction.
  That copy is deliberately **not** symbol-prefixed — the Go runtime resolves
  `_cgo_init`, `runtime.iscgo` and `runtime.set_crosscall2` by fixed name, so a
  prefix would disconnect the bootstrap instead of relocating it. One binary
  therefore holds exactly one fakecgo: linking such a package alongside stock purego
  fails with a duplicated-definition error. If you need `CGO_ENABLED=0` *and* a
  purego dependency, use `linkname` mode, which gets fakecgo from purego itself.

  The choices below are the valid rows in `TestTierMatrixBuilds`; they are not
  intended as a list of future configurations.

  | mode and options | supported `CGO_ENABLED` | reflection tier | can drop purego? | inbound callbacks |
  | --- | --- | --- | --- | --- |
  | `linkname` | `0`, `1` | `-with-register` if needed | no | use `purego.NewCallback` |
  | `linkname -with-register` | `0`, `1` | included | no | use `purego.NewCallback` |
  | `inline -prefix name_` | `1` | unavailable | yes | add `-with-callbacks` |
  | `inline -prefix name_ -with-fakecgo` | `0`, `1` | unavailable | yes | add `-with-callbacks` |

  `-with-callbacks` is inline-only. Under `CGO_ENABLED=0` it needs
  `-with-fakecgo`, because its trampoline enters Go through the fixed runtime
  symbol `crosscall2`. Do not combine `-with-fakecgo` with stock purego in one
  binary: both provide the runtime bootstrap.

  `-with-errno` is inline-only too. It adds `CallErrno(fn, n, args, floatMask)
  (r1, r2 uintptr, errno int32)` for C functions that report failure through
  errno. On linux/amd64 and linux/arm64 it runs a second trampoline entry that
  calls the stock one and then `__errno_location`, on the same thread; that
  address is resolved with `dlsym` at init, because the external linker rejects
  a direct call to a dynamic import. `Call` and `CallFloat` keep the stock
  trampoline and pay nothing. On darwin `CallErrno` returns what `Call` returns
  as `r3`.

### What gets ejected

The default set is the call bridge only: the funnel, the dispatch seam, the
windows/amd64 path, a version-pinned `go.mod` fragment, the purego version gate
(`linkname` mode), and the ABI-guard tests. Two
tiers are opt-in, because most consumers do not use them:

- **`-with-loader`** adds `Open`/`Sym`/`Close`. Consumers typically resolve symbols
  with `purego.Dlopen`/`purego.Dlsym` directly and never call these, so ejecting them
  by default left a loader in the consumer's tree that nothing referenced. `inline`
  mode ignores this flag — its zero-dependency goal requires the dlfcn loader it emits
  itself, so it always has one.
- **`-with-register`** adds the reflection tier (`Register`, `RegisterLib`,
  `NewCallback`), which keeps a real purego import and so cannot be zero-dep.

### Checking a copy against upstream

By default `ffi-eject` also emits the conformance suite — the `ffitest` package,
retargeted at the ejected package — as `conformance_*_test.go` in the output
directory. Ejected code is a copy and can drift, and comparing bytes with upstream
only tells you a file changed; the suite tells you whether anything broke, and does
not confuse an intentional local edit for a regression. Only the tiers actually
ejected are emitted, since a test for an absent tier fails to build rather than
reporting drift. Pass `-with-conformance-tests=false` to skip it.

This works because `ffitest` is black-box by construction: every test names only
exported identifiers, so retargeting a copy is a matter of repointing one import.

The suite covers behavior; `-verify` covers the bytes. Every copied file carries a
provenance banner naming the `tmc/ffi` and purego versions it was cut against and
the command that regenerates it:

```go
// Code generated by ffi-eject from github.com/tmc/ffi; DO NOT EDIT.
//
// tmc/ffi:    v0.1.0
// purego:     v0.11.3
// regenerate: ffi-eject -o ./internal/ffi -pkg ffi -with-wrappers
```

Re-run that command with `-verify` and `ffi-eject` compares the directory against
what it would write now, reporting every file that differs or is missing and
exiting non-zero — enough for a consumer to gate CI on the copy staying in sync.
That catches the two things the conformance suite cannot: a local edit that still
passes the tests, and files upstream added after the eject. Files in the directory
that `ffi-eject` did not write are listed but are not drift; an ejected package is
a normal Go package and may hold the consumer's own code.

The suite covers behavior. `cmd/ffivet` (below) is the companion static check, run
by consumers against their own call sites; it installs from its own nested module
and is designed to work in a consumer that does not depend on ffi.

### Generated wrappers

`-with-wrappers` runs `cmd/ffi-callgen`, which generates typed `Call<N>` and
`Call<N>Float<W>x<C>` wrappers from a pattern JSON, so callers pass real Go types
instead of building a `[MaxArgs]uintptr` array and a float mask by hand. Each
generated wrapper carries `//go:uintptrescapes`, so a Go pointer converted to
`uintptr` **in the wrapper's own argument list** is pinned for the duration of the
call and needs no separate guard from the caller. The lower-level `Call`/`CallFloat`
do not pin — see [Keeping pointer arguments alive](#keeping-pointer-arguments-alive).
The wrappers pass every integer as an 8-byte word, so on darwin/arm64 a C function
with an `int`, `short`, `char`, or `bool` past its eighth integer argument needs
`CallWidths` or an ffi-gen wrapper instead.

## How it works

On the trampoline platforms (everything except windows/amd64), `Call` reaches
purego's C-call trampoline via `//go:linkname` (`runtime.cgocall` +
`github.com/ebitengine/purego.syscallXABI0`) but supplies its **own** argument
buffer and `sync.Pool`, so it never touches purego's internal pool (whose entries
are typed to purego's own unexported `syscallArgs`).

On windows/amd64 there is no linkname and no purego coupling: `Call` goes through
`syscall.SyscallN`, and the Go runtime mirrors the first argument slots into the
vector registers per the Win64 convention, so a float's bit pattern placed in its
positional slot is passed correctly and the float result comes back in the second
result register.

## Keeping pointer arguments alive

`Call` takes C-pointer arguments as bare `uintptr`. The garbage collector does
**not** treat a `uintptr` as a reference, so if a Go object's only live reference
is a `uintptr(unsafe.Pointer(x))` argument, the GC may move or free it *during*
the call and the C function will dereference freed or relocated memory. When you
pass a pointer into Go-allocated memory, pin it for the whole call:

```go
buf := make([]byte, n)
var p runtime.Pinner
p.Pin(&buf[0]) // forces buf to the heap and pins it there
args[0] = uintptr(unsafe.Pointer(&buf[0]))
r1, _, _ := ffi.Call(fn, 1, &args, 0)
p.Unpin()
```

`runtime.KeepAlive(buf)` after the call is **not sufficient by itself**: it stops
the object from being *freed*, but not from *moving*. A stack-resident object
moves whenever its goroutine stack grows or the GC relocates the stack, and the
laundered `uintptr` silently goes stale — the C write lands at the old address
(`noescape_probe_test.go` demonstrates this deterministically; it also surfaced
as an intermittent CI failure before the contract was corrected). The `calls/`
wrappers avoid the ceremony entirely: they are marked `//go:uintptrescapes`, so a
pointer converted at the wrapper's call site is heap-escaped and kept alive
automatically.

Pointers into C-allocated memory (from `malloc`, `Dlsym`, etc.) need no such care.

### ffivet

`cmd/ffivet` is a `go vet` analyzer that flags this mistake at build time —
a Go pointer laundered into an `ffi` call without being kept alive across it:

    go install github.com/tmc/ffi/cmd/ffivet@latest
    go vet -vettool=$(which ffivet) ./...

A bare post-call `runtime.KeepAlive` does **not** discharge a laundering: it stops
reclamation but not movement, so it is unsound for any buffer escape analysis leaves
on the stack. The analyzer cannot see escape-analysis results, so this is
deliberately over-broad — it also flags heap-resident buffers whose `KeepAlive` is
sufficient today. That is the intended trade: whether a buffer lands on the stack is
a compiler decision that can change under an unrelated edit, so a rule that depends
on it is not one you can apply by reading your own code. Pass `-require-pinner=false`
to restore the older permissive behavior while converting existing call sites.

For a finding that is intended — a pointer whose provenance is documented rather
than derivable, or a test that deliberately demonstrates the hazard — waive it in
place with a reason:

```go
u := uintptr(unsafe.Pointer(p)) //ffivet:ignore p is C-allocated, see Alloc's doc
```

The directive suppresses diagnostics on its own line and the line after it; a bare
directive with no reason suppresses nothing and is itself reported. The scope is
two lines rather than a whole function so a waiver cannot silently cover findings
nobody reviewed, and `-report-ignored` re-surfaces every suppressed diagnostic,
marked, so an audit sees all findings rather than only the unwaived ones.

It is order- and coverage-aware: a `runtime.KeepAlive` counts only when it appears
*after* the call, a `runtime.Pinner.Pin` counts wherever it brackets the call, and
when the laundered value is a plain variable the guard must name *that* variable —
so `KeepAlive(a)` no longer silences a leaked `b`. It recognizes launderings
written as `uintptr(unsafe.Pointer(x))`, as pointer arithmetic (`unsafe.Add` /
`unsafe.Slice`), and through a named type whose underlying type is `uintptr`;
`unsafe.Pointer(someUintptr)` round-trips of a C address are left alone.

It lives in its own module so its `golang.org/x/tools` dependency does not reach
consumers of `github.com/tmc/ffi`. It is a lint, not a proof: it does not follow a
pointer laundered through another function or stored on the heap, so a clean run
means "no obvious violation," not "provably safe."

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
ebitengine/purego#431 (v0.11.0-alpha.2) — most recently verified at the current
pin, v0.11.3. v0.11.0 differs from alpha.6 only by a zero-width
`structs.HostLayout` marker added to `syscallArgs`, v0.11.1 changes the
trampolines only to zero the errno slot on platforms that do not capture errno
(ebitengine/purego#510), and v0.11.2–v0.11.3 fix per-OS `pthread_sigmask`
constants in `internal/fakecgo` (ebitengine/purego#553) and linux/386 stack
alignment (ebitengine/purego#558) without touching `syscallArgs` or the
amd64/arm64 trampolines — but the funnel's pool contract changed
within the v0.11 alpha series (#452 removed the pool, #457 restored it and fixed a
recycle-aliasing bug), which is why the coupling is versioned rather than treated
as a stable API.

The pin is a `go.mod` *minimum*, not a lock: under minimal version selection a
consumer whose module graph requires a newer purego will build against that newer
version, and the guard tests — which run here, not in downstream builds — will not
catch a layout change. Downstream consumers that care should run this module's
guard suite against their selected purego version in their own CI.

An ejected `linkname` copy closes that gap at run time. Its
`purego_version_gate.go` reads `debug.ReadBuildInfo` at package init and panics
if the linked purego (the replacement's version, if replaced) is not the version
the copy was ejected against, naming both versions and the regenerate command:

    panic: ffi: linked github.com/ebitengine/purego v0.11.1, but this ejected bridge
    was verified only against v0.11.3; [...] re-eject against v0.11.1 and re-run its
    ABI guard tests: ffi-eject -o internal/ffi -pkg ffi

A binary with no build info, without purego, or with purego replaced by a local
directory (which has no version) is not checked. The check runs once at init;
`Call` is unchanged.

## Testing — run BOTH CGO modes

The `syscallXABI0` trampoline address is the same in both CGO modes (it is fixed
at link time by a `DATA` directive in purego's per-arch assembly). What differs is
the runtime/fakecgo thread bootstrap that `runtime.cgocall` relies on. Because
consumers may build either way, CI must exercise both:

    CGO_ENABLED=1 go test ./...
    CGO_ENABLED=0 go test ./...

On an arm64 Mac the amd64 leg is worth running too, since the struct-placement
bugs noted above are amd64-only and the cc fixtures build for the test binary's
architecture rather than the host's. `GOARCH=amd64 go test ./...` needs a working
`go_darwin_amd64_exec` on PATH; where that wrapper is missing or broken, build the
test binary and run it under Rosetta directly:

    GOARCH=amd64 go test -c -o "$TMPDIR/ffitest.test" ./ffitest
    (cd ffitest && "$TMPDIR/ffitest.test")

For linux/arm64 from an arm64 Mac, `scripts/go_linux_arm64_exec` runs the test
binary in a container (needs docker, e.g. `colima start`):

    PATH=$PWD/scripts:$PATH GOOS=linux GOARCH=arm64 go test ./...

The tests are split by what they need to see. `ffitest` is the black-box
conformance suite: it uses only the exported API, which is what lets `ffi-eject`
retarget it at an ejected copy. What stays in `package ffi` is what genuinely
requires the inside — `abi_layout_test.go`, which asserts the layout of the
unexported `syscallArgs` and the address of the `syscallXABI0` trampoline. A test
that cannot be written without an unexported name is a compile error in `ffitest`,
which makes "is the public surface sufficient?" a question the compiler answers.

`ffitest` also holds the deliberately unsound `noescape_probe_test.go`, which must
keep doing the thing `ffivet` rejects in order to demonstrate why. Keeping it out of
`package ffi` is what lets the library's own lint be a clean gate: `ffivet .` exits
zero, and the expected findings are contained in `ffitest`.

## Supported platforms

darwin, freebsd, linux, netbsd on amd64 and arm64; windows on amd64 and arm64.

windows/arm64 uses the same trampoline path as the Unix targets (purego's
assembly covers it); windows/amd64 uses `syscall.SyscallN`. On windows/arm64 the
trampoline never captures errno or `GetLastError`, so `r3` is meaningless there and
last-error is unavailable — same limitation as purego's own `RegisterFunc` on that
target.

On darwin `Call` narrows `r3` to 32 bits before returning it. purego's trampoline
reads errno with an 8-byte load through the `int*` that `__error()` returns, so
the upper half of the slot is unrelated thread-local memory that varies from call
to call; without the narrowing a caller testing `r3 != 0` sees a nonzero value
after a call that succeeded. errno is a C `int`, so nothing is lost.
`ffitest/errno_test.go` compares the whole `uintptr`.

On linux/amd64 and linux/arm64 the pinned purego does not capture errno, and `r3`
is 0. An inline eject made with `ffi-eject -with-errno` adds `CallErrno`, which
returns errno, read as a 32-bit C `int`, for just the calls that use it; plain
`Call` is unchanged. freebsd and netbsd return 0. On every platform errno means
something only when the call's result signals failure. `ffitest/errno_test.go`
checks `r3` on each Unix target (errno on darwin, 0 elsewhere), and a
`-with-errno` eject adds a conformance test for `CallErrno`.

Not supported: 386, arm, ppc64le. loong64, riscv64, and s390x are deliberately
excluded: their `float32` argument encoding differs (big-endian high-half on
s390x; NaN-boxing on loong64/riscv64) and is not yet handled or tested here, so a
`float32` call would silently miscompute.

### Local struct registration

`RegisterFunc(&fn, address) error` uses a local marshaler on linux/arm64,
darwin/arm64 and the System V amd64 platforms (darwin, freebsd, linux, netbsd).
Unlike `Register`, it does not call purego's reflective marshaler.

On arm64 it copies small non-HFA structs as integer memory chunks, including the
final partial word of a 12-byte struct. This avoids the reported three-int32
argument truncation and mixed int64/float64 placement defects in stock
registration. Arguments must fit in eight integer and eight float registers:
scalar integers, bools, floats, pointers, and plain-data structs of 1–16 bytes.
Results may be scalar or small non-HFA structs. It rejects HFA, large structs, and
stack arguments.

On amd64 it classifies each eightbyte of a struct as INTEGER or SSE, as the
System V ABI specifies, so mixed int/float structs are split between general and
XMM registers. Arguments past the six integer or eight XMM registers, and structs
larger than 16 bytes, go on the stack; a struct result larger than 16 bytes comes
back through a hidden pointer. It rejects a struct result returned in XMM0 and
XMM1 (two SSE eightbytes) and signatures needing more than `MaxArgs` words.

Everywhere it rejects pointer fields in structs, unexported or blank fields,
strings, slices, function values, variadics, and unsupported platforms.
Go struct layout must match C. Pointer arguments are pinned during the call;
retained pointers and addresses already converted to uintptr remain the caller's
responsibility. Check the returned error: an unsupported signature leaves the
function variable unchanged. Do not fall back to stock registration for it.

Inline ejection includes this API with `-with-register`; linkname mode retains
its existing stock `Register` API. For example, from the `cmd/ffi-eject` module:

```sh
go run . -src ../.. -mod "$CONSUMER" -o "$CONSUMER/internal/ffi" \
  -mode inline -pkg ffi -prefix nvidiaffi_ \
  -target darwin/arm64,linux/arm64 -with-register -purego-version v0.11.3
```

The consumer module must resolve the pinned purego source (`go mod download github.com/ebitengine/purego`). Use `CGO_ENABLED=1` when its loader or other
packages still import stock purego. `-with-fakecgo` is only for binaries with no
other fakecgo copy. `NewCallback` remains a separate `-with-callbacks` option.

Keep the FFI source revision, purego version, target list, and options pinned in
the regeneration workflow. The marshaler is a versioned FFI source file copied
with the normal provenance banner; it is not an assembly `-patch`, and editing
the ejected copy is not durable. Re-run the same command with `-verify` to detect
drift, and run the emitted conformance tests on each deployment target. The
conformance suite checks the exact 12-byte input, independent return and identity,
8/16-byte controls, mixed fields, and a following scalar/pointer in a subprocess.
The ejector's regression test also corrupts the last struct word and requires
both the behavioral check and the drift check to fail.

The argument allocation follows [AAPCS64 rules B.5 and C.12](https://github.com/ARM-software/abi-aa/blob/main/aapcs64/aapcs64.rst)
within the supported register-only subset. Darwin and Linux runtime receipts
must be recorded separately; a Darwin pass does not qualify DGX or NCCL calls.


## Releasing ffi-eject

Once the root module's `v0.1.0` tag is available to Go, run these commands
from `cmd/ffi-eject`:

```sh
export GOWORK=off
go mod edit -dropreplace=github.com/tmc/ffi
go get github.com/tmc/ffi@v0.1.0
go mod tidy
go test ./...
go vet ./...
```

Commit the module update, then tag that commit `cmd/ffi-eject/v0.1.0`.
