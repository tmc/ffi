package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tmc/ffi/internal/vendorcore"
)

// defaultMaxCallbacks matches purego's maxCB, so -with-callbacks behaves like
// stock purego unless -max-callbacks asks for something else. The table is
// generated rather than copied, so the number is a knob here and not a constant
// baked into a checked-in 2000-entry assembly file.
const defaultMaxCallbacks = 2000

// callbackEntrySize is the byte size of one entry in the generated callbackasm
// dispatch table, per architecture. The two shapes are genuinely different, not
// two spellings of the same thing:
//
//   - arm64 loads the callback index into R12 and branches, two instructions,
//     8 bytes. callbackasm1 reads the index straight out of R12.
//   - amd64 emits a bare CALL with no index register at all, 5 bytes. The index
//     is recovered inside callbackasm1 by subtracting the address of callbackasm
//     from the return address and dividing by this same 5.
//
// So a table written to the arm64 shape assembles cleanly on amd64 and then
// dispatches to the wrong Go function — silently, because every entry is still a
// valid instruction. That is why this table is the single source for both the
// generator below and the emitted callbackasmAddr: the stride is arithmetic
// shared between the table's layout and the address computed into it, and the two
// disagreeing is not a build failure.
var callbackEntrySize = map[string]int{
	"amd64": 5,
	"arm64": 8,
}

// callbackArchFiles names the upstream file that defines callbackasm1 per
// architecture, and whether the sliced syscallX vendoring already carries it.
//
// The per-architecture divergence here is the thing most likely to be got wrong.
// On amd64 callbackasm1 sits in sys_amd64.s below the syscallX trampoline, so it
// arrives by widening the slice that used to cut it off. On arm64 it is in
// sys_unix_arm64.s, a file the inline plan does not otherwise name at all —
// sys_arm64.s contains no callbackasm whatsoever. A fix that only widened the
// slice would look right on amd64 and emit nothing on arm64.
var callbackArchFiles = map[string]string{
	"amd64": "", // carried by the widened sys_amd64.s slice
	"arm64": "sys_unix_arm64.s",
}

// planCallbacks returns the files -with-callbacks adds to an inline eject: the
// arm64 half of callbackasm1, a generated dispatch table per architecture, the Go
// half that the assembly calls back into, and the layout guard on the struct they
// share.
//
// The Go half and the assembly are emitted together, and have to be: callbackasm1
// reads callbackArgs by the field offsets go_asm.h derives from the Go
// declaration, so neither one compiles or behaves without the other.
//
// seenHeaders is the caller's set of already-planned vendored headers, so a header
// this path and the syscallX path both need is planned once.
func planCallbacks(o options, puregoSrc, puregoVersion string, patches *patchSet, seenHeaders map[string]bool) ([]plannedFile, error) {
	var out []plannedFile

	for _, arch := range []string{"amd64", "arm64"} {
		upstream := callbackArchFiles[arch]
		if upstream == "" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(puregoSrc, upstream))
		if err != nil {
			return nil, fmt.Errorf("read purego %s: %w", upstream, err)
		}
		src, patched, err := patches.apply(upstream, string(body))
		if err != nil {
			return nil, err
		}
		src = vendorcore.StripSPDX(src)
		if !strings.Contains(src, "TEXT callbackasm1(SB)") {
			return nil, fmt.Errorf("purego %s no longer defines TEXT callbackasm1", upstream)
		}
		// sys_unix_arm64.s includes abi_arm64.h, which lives in the purego module
		// and not on the assembler's include path. The include is kept and the
		// header vendored, rather than dropped: the file happens to use none of
		// that header's macros today, but keeping it means an upstream edit that
		// starts using one does not silently stop assembling, and vendoring it
		// costs one file that vendorHeaders already knows how to plan. Dropping a
		// local header is how inline mode previously shipped unbuildable on the
		// amd64 unixes.
		headers, err := vendorHeaders(src, puregoSrc, puregoVersion, seenHeaders, patches)
		if err != nil {
			return nil, fmt.Errorf("vendor headers for purego %s: %w", upstream, err)
		}
		out = append(out, headers...)
		src = vendorcore.RenameIncludes(src, vendorHeaderName)

		note := "purego callbackasm1, prefixed for inline ffi-eject output."
		origin := "copy:" + filepath.Join(puregoSrc, upstream)
		if patched {
			note += " " + patches.note(upstream)
		}
		out = append(out, plannedFile{
			name:    "vendor_" + upstream,
			origin:  originPrefix(patched) + origin,
			content: inlineHeader(puregoVersion, note) + "\n" + vendorcore.ApplyPrefix(o.prefix, src),
		})
	}

	for _, arch := range []string{"amd64", "arm64"} {
		table, err := emitCallbackTable(arch, o.maxCallbacks)
		if err != nil {
			return nil, err
		}
		out = append(out, plannedFile{
			name:    "vendor_zcallback_" + arch + ".s",
			origin:  "emit:callback-table-" + arch,
			content: vendorcore.ApplyPrefix(o.prefix, table),
		})
	}

	out = append(out,
		plannedFile{
			name:    "vendor_callbacks.go",
			origin:  "emit:callbacks",
			content: vendorcore.ApplyPrefix(o.prefix, emitCallbacks(o.pkg, o.maxCallbacks)),
		},
		plannedFile{
			name:    "vendor_callbacks_guard_test.go",
			origin:  "emit:callbacks-guard",
			content: emitCallbacksGuard(o.pkg, o.maxCallbacks),
		},
	)
	return out, nil
}

// emitCallbackTable generates the callbackasm dispatch table for one
// architecture: n entries, each one branching to callbackasm1 with the index it
// stands for recoverable from where control entered.
//
// It is generated rather than copied from purego's zcallback_<arch>.s for three
// reasons: -max-callbacks can then size it, the branch target is emitted here so
// the symbol prefixing is a plain rewrite of text this tool wrote, and a consumer
// does not review a 4000-line generated file on every purego bump.
//
// The file name carries the _<arch> suffix, so the toolchain's own implicit
// constraint selects it; the explicit tag is the GOOS half only, matching upstream.
func emitCallbackTable(arch string, n int) (string, error) {
	if n < 1 {
		return "", fmt.Errorf("-max-callbacks must be at least 1, got %d", n)
	}
	size, ok := callbackEntrySize[arch]
	if !ok {
		return "", fmt.Errorf("no callback table shape for %s", arch)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "// Code generated by ffi-eject; DO NOT EDIT.\n")
	fmt.Fprintf(&b, "// callbackasm is a table of %d entries of %d bytes each. C code enters it at\n", n, size)
	fmt.Fprintf(&b, "// callbackasm+index*%d; callbackasm1 turns that entry point back into the index\n", size)
	fmt.Fprintf(&b, "// and dispatches to the registered Go function. The %d-byte stride is shared with\n", size)
	fmt.Fprintf(&b, "// callbackasmAddr in vendor_callbacks.go, which computes the addresses handed out.\n")
	fmt.Fprintf(&b, "\n//go:build darwin || freebsd || linux || netbsd\n\n")
	fmt.Fprintf(&b, "#include \"textflag.h\"\n\n")
	fmt.Fprintf(&b, "TEXT callbackasm(SB), NOSPLIT|NOFRAME, $0\n")
	switch arch {
	case "amd64":
		// No index register: each entry is a bare 5-byte CALL, and callbackasm1
		// derives the index from the return address it was called with.
		for range n {
			fmt.Fprintf(&b, "\tCALL callbackasm1(SB)\n")
		}
	case "arm64":
		// R12 is volatile in the C ABI, so the entry can load the index into it
		// and branch without saving anything.
		for i := range n {
			fmt.Fprintf(&b, "\tMOVD $%d, R12\n", i)
			fmt.Fprintf(&b, "\tB    callbackasm1(SB)\n")
		}
	}
	return b.String(), nil
}

// emitCallbacks returns the Go half of the callback path: the registry the
// assembly indexes into, the callbackArgs struct it fills by go_asm.h offset, the
// reflective dispatch it calls through crosscall2, and NewCallback.
//
// NewCallback keeps purego's exact signature and its CDecl-must-be-first rule, so
// consumer code written against purego.NewCallback ports to the ejected package
// unchanged.
//
// What it deliberately does not keep is purego's struct classification.
// callbackWrap upstream reaches into struct_<arch>.go to place aggregate
// arguments and returns, which is a body of work the calls path does not eject
// either. A struct argument is rejected at registration time, where the message
// can say so, rather than misplaced at call time where it cannot.
func emitCallbacks(pkg string, maxCB int) string {
	return fmt.Sprintf(`// Code generated by ffi-eject; DO NOT EDIT.
// The Go half of the vendored callback path. The assembly in
// vendor_zcallback_<arch>.s and vendor_sys_<arch>.s reads callbackArgs by the
// field offsets go_asm.h derives from the declaration below, so a field reordered
// or resized here is silent memory corruption rather than a build error. The
// layout guard in vendor_callbacks_guard_test.go is what makes it loud.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package %s

import (
	"reflect"
	"runtime"
	"sync"
	"unsafe"
)

// CDecl marks a callback as using the __cdecl calling convention. It is
// meaningful only on 386 Windows, which this package does not target; it exists
// so code written against purego.NewCallback compiles here unchanged.
type CDecl struct{}

// maxCallbacks is the number of entries in the generated callbackasm table. It
// bounds the registry because a registered callback is never released: its
// address may be retained by C indefinitely, and there is no contract that says
// when C is done with it.
const maxCallbacks = %d

// callbackArgs is the frame the assembly builds on its stack and passes to
// callbackWrap through crosscall2.
//
// result is [4]uintptr because the trampolines read all four slots on the way
// back out: amd64 restores X0/X1 from slots 2 and 3 for SSE-classified returns,
// and arm64 loads F0-F3 from all four. Narrowing it would leave the assembly
// reading past the end of the struct.
type callbackArgs struct {
	index uintptr
	// args points at the argument block the trampoline saved, laid out as the
	// float registers, then the integer registers, then the stack arguments.
	args unsafe.Pointer
	// result is written by callbackWrap and read back by the trampoline.
	result [4]uintptr
}

// cbs is the registry the callback index selects from. It is a fixed array rather
// than a slice because the index arrives from assembly and the table it indexes
// has a compiled-in size.
var cbs struct {
	lock  sync.Mutex
	numFn int
	funcs [maxCallbacks]reflect.Value
}

// callbackasm is the generated dispatch table in vendor_zcallback_<arch>.s. The
// linkname names the assembly symbol; both sides are rewritten together by the
// symbol prefixing, and a mismatch is an undefined-symbol link error.
//
//go:linkname __callbackasm callbackasm
var __callbackasm byte

var callbackasmABI0 = uintptr(unsafe.Pointer(&__callbackasm))

// callbackWrap_call exists so the assembly can load an ABIInternal function
// pointer without the <ABIInternal> tag, which is only allowed inside the
// runtime. The trampolines dereference this closure; renaming it breaks them.
var callbackWrap_call = callbackWrap

const ptrSize = unsafe.Sizeof((*int)(nil))

// callbackMaxFrame bounds how far into the saved argument block callbackWrap will
// read. It is a window onto the trampoline's frame, not an allocation.
const callbackMaxFrame = 64 * ptrSize

// NewCallback converts a Go function into a C function pointer, for C APIs that
// call back into the caller. The function may take arguments no larger than a
// uintptr and return at most one value.
//
// Callbacks are never released: the returned address may be retained by C for the
// life of the process. At most maxCallbacks may exist at once, so a caller that
// registers per closure rather than per signature will eventually panic. A C API
// with a userdata or context parameter should register one callback per signature
// and carry the closure's identity through that parameter instead.
func NewCallback(fn any) uintptr {
	ty := reflect.TypeOf(fn)
	// Checked before NumIn, which panics with a reflect-internal message for a
	// non-func and dereferences nil for an untyped nil (ebitengine/purego#507).
	if ty == nil || ty.Kind() != reflect.Func {
		panic("%[1]s: the type must be a function but was not")
	}
	if reflect.ValueOf(fn).IsNil() {
		panic("%[1]s: function must not be nil")
	}
	for i := 0; i < ty.NumIn(); i++ {
		in := ty.In(i)
		if !in.AssignableTo(reflect.TypeFor[CDecl]()) {
			continue
		}
		if i != 0 {
			panic("%[1]s: CDecl must be the first argument")
		}
	}
	return compileCallback(fn)
}

func compileCallback(fn any) uintptr {
	val := reflect.ValueOf(fn)
	if val.Kind() != reflect.Func {
		panic("%[1]s: the type must be a function but was not")
	}
	if val.IsNil() {
		panic("%[1]s: function must not be nil")
	}
	ty := val.Type()
	for i := 0; i < ty.NumIn(); i++ {
		in := ty.In(i)
		switch in.Kind() {
		case reflect.Struct:
			if i == 0 && in.AssignableTo(reflect.TypeFor[CDecl]()) {
				continue
			}
			// Struct arguments need the by-value classification rules this
			// package does not eject. Refusing at registration says so; placing
			// them wrong at call time would not.
			panic("%[1]s: struct callback arguments are not supported")
		case reflect.Interface, reflect.Func, reflect.Slice,
			reflect.Chan, reflect.Complex64, reflect.Complex128,
			reflect.String, reflect.Map, reflect.Invalid:
			panic("%[1]s: unsupported argument type: " + in.Kind().String())
		}
	}
	switch {
	case ty.NumOut() > 1:
		panic("%[1]s: callbacks can only have one return")
	case ty.NumOut() == 1:
		switch ty.Out(0).Kind() {
		case reflect.Pointer, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
			reflect.Bool, reflect.UnsafePointer:
		default:
			panic("%[1]s: unsupported return type: " + ty.String())
		}
	}

	cbs.lock.Lock()
	defer cbs.lock.Unlock()
	if cbs.numFn >= maxCallbacks {
		panic("%[1]s: the maximum number of callbacks has been reached")
	}
	cbs.funcs[cbs.numFn] = val
	cbs.numFn++
	return callbackasmAddr(cbs.numFn - 1)
}

// callbackWrap is called from the trampoline, through crosscall2, once C has
// entered the dispatch table. It reads the arguments out of the saved register
// and stack block and calls the registered function reflectively.
func callbackWrap(a *callbackArgs) {
	cbs.lock.Lock()
	fn := cbs.funcs[a.index]
	cbs.lock.Unlock()
	fnType := fn.Type()
	args := make([]reflect.Value, fnType.NumIn())
	frame := (*[callbackMaxFrame]uintptr)(a.args)

	// floatsN and intsN count register slots consumed, and stackSlot indexes the
	// stack area that begins after both register files.
	var floatsN, intsN int
	stackSlot := numOfIntegerRegisters() + numOfFloatRegisters()
	// Darwin's arm64 C ABI packs small stack arguments without padding them to a
	// word, so that case tracks a byte offset rather than a slot index.
	stackByteOffset := uintptr(0)

	for i := range args {
		inType := fnType.In(i)
		if inType.Kind() == reflect.Struct {
			// Only CDecl reaches here; compileCallback rejected the rest.
			args[i] = reflect.Zero(inType)
			continue
		}
		slots := int((inType.Size() + ptrSize - 1) / ptrSize)
		switch inType.Kind() {
		case reflect.Float32, reflect.Float64:
			if floatsN+slots > numOfFloatRegisters() {
				args[i] = callbackStackArg(a.args, frame, &stackSlot, &stackByteOffset, inType, slots)
			} else {
				args[i] = reflect.NewAt(inType, unsafe.Pointer(&frame[floatsN])).Elem()
			}
			floatsN += slots
		default:
			if intsN+slots > numOfIntegerRegisters() {
				args[i] = callbackStackArg(a.args, frame, &stackSlot, &stackByteOffset, inType, slots)
			} else {
				// The integer registers begin after the float registers.
				args[i] = reflect.NewAt(inType, unsafe.Pointer(&frame[intsN+numOfFloatRegisters()])).Elem()
			}
			intsN += slots
		}
	}

	ret := fn.Call(args)
	if len(ret) == 0 {
		return
	}
	switch k := ret[0].Kind(); k {
	case reflect.Uint, reflect.Uint64, reflect.Uint32, reflect.Uint16, reflect.Uint8, reflect.Uintptr:
		a.result[0] = uintptr(ret[0].Uint())
	case reflect.Int, reflect.Int64, reflect.Int32, reflect.Int16, reflect.Int8:
		a.result[0] = uintptr(ret[0].Int())
	case reflect.Bool:
		if ret[0].Bool() {
			a.result[0] = 1
		} else {
			a.result[0] = 0
		}
	case reflect.Pointer, reflect.UnsafePointer:
		a.result[0] = ret[0].Pointer()
	default:
		panic("%[1]s: unsupported kind: " + k.String())
	}
}

// callbackStackArg reads one argument out of the stack area of the saved frame,
// advancing whichever cursor that platform's ABI uses.
func callbackStackArg(argsBase unsafe.Pointer, frame *[callbackMaxFrame]uintptr, stackSlot *int, stackByteOffset *uintptr, inType reflect.Type, slots int) reflect.Value {
	if isDarwin && runtime.GOARCH == "arm64" {
		// Darwin arm64 packs stack arguments tightly, so the cursor is a byte
		// offset aligned to the type rather than a word index.
		base := unsafe.Add(argsBase, *stackSlot*int(ptrSize))
		align := uintptr(inType.Align())
		if *stackByteOffset%%align != 0 {
			*stackByteOffset = (*stackByteOffset + align - 1) &^ (align - 1)
		}
		v := reflect.NewAt(inType, unsafe.Add(base, *stackByteOffset)).Elem()
		*stackByteOffset += inType.Size()
		return v
	}
	v := reflect.NewAt(inType, unsafe.Pointer(&frame[*stackSlot])).Elem()
	*stackSlot += slots
	return v
}

// numOfFloatRegisters and numOfIntegerRegisters describe how many arguments of
// each class the C ABI passes in registers before spilling to the stack. They are
// what the layout of the trampoline's saved frame means.
func numOfFloatRegisters() int { return 8 }

func numOfIntegerRegisters() int {
	if runtime.GOARCH == "amd64" {
		return 6
	}
	return 8
}

// callbackasmAddr returns the address of the dispatch-table entry for callback i.
//
// The entry sizes here must match the table vendor_zcallback_<arch>.s actually
// emits, and on amd64 also the divisor callbackasm1 uses to recover the index
// from its return address. All three come from one table in ffi-eject; a value
// that drifts from the others dispatches to the wrong Go function without failing
// to build.
func callbackasmAddr(i int) uintptr {
	var entrySize int
	switch runtime.GOARCH {
	default:
		panic("%[1]s: callbacks are not supported on " + runtime.GOARCH)
	case "amd64":
		// One bare CALL instruction per entry.
		entrySize = %[3]d
	case "arm64":
		// MOVD of the index into R12, then a branch.
		entrySize = %[4]d
	}
	return callbackasmABI0 + uintptr(i*entrySize)
}
`, pkg, maxCB, callbackEntrySize["amd64"], callbackEntrySize["arm64"])
}

// emitCallbacksGuard returns the layout guard on callbackArgs, written into the
// ejected package the way the syscallArgs guard already is.
//
// It is worth more than the syscallArgs one. Both structs are read by assembly
// through go_asm.h offsets, but a drifted syscallArgs tends to produce a visibly
// wrong call result, while a drifted callbackArgs has the trampoline writing its
// return value through whatever the struct now holds at that offset. The failure
// is memory corruption at a distance, and nothing else in the ejected package
// would catch it.
func emitCallbacksGuard(pkg string, maxCB int) string {
	return fmt.Sprintf(`// Code generated by ffi-eject; DO NOT EDIT.
// Layout guard for the callback path: callbackasm1 reads and writes callbackArgs
// by go_asm.h field offsets, so a reorder or a narrowed result array is silent
// memory corruption rather than a build failure.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package %s

import (
	"testing"
	"unsafe"
)

func TestEjectedCallbackArgsLayout(t *testing.T) {
	const word = unsafe.Sizeof(uintptr(0))
	// index, args, result[4].
	const wantWords = 1 + 1 + 4
	if got := unsafe.Sizeof(callbackArgs{}); got != wantWords*word {
		t.Fatalf("callbackArgs size = %%d bytes, want %%d; the trampolines read all four result slots", got, wantWords*int(word))
	}
	var a callbackArgs
	for _, c := range []struct {
		name string
		off  uintptr
		want uintptr
	}{
		{"index", unsafe.Offsetof(a.index), 0},
		{"args", unsafe.Offsetof(a.args), 1},
		{"result", unsafe.Offsetof(a.result), 2},
	} {
		if got := c.off / word; got != c.want {
			t.Errorf("Offsetof(%%s) = word %%d, want %%d; the assembly writes this offset", c.name, got, c.want)
		}
	}
}

// TestEjectedCallbackTablePopulated confirms the generated dispatch table linked
// in. A zero here means the //go:linkname to callbackasm resolved to nothing, and
// every callback address handed to C would be an offset from null.
func TestEjectedCallbackTablePopulated(t *testing.T) {
	if callbackasmABI0 == 0 {
		t.Fatal("callbackasmABI0 == 0: the generated callbackasm table did not link")
	}
	if got := callbackasmAddr(1) - callbackasmABI0; got == 0 {
		t.Fatal("callbackasmAddr does not advance by entry; every callback would enter the table at index 0")
	}
	if cbs.numFn > %d {
		t.Fatalf("registry holds %%d callbacks, more than the table has entries", cbs.numFn)
	}
}
`, pkg, maxCB)
}
