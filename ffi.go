package ffi

import "errors"

// ErrCgoDisabled is returned by inline-mode entry points ([Open], [Sym],
// [Close], [RegisterFunc]) when built under CGO_ENABLED=0 without a
// fakecgo bootstrap.
var ErrCgoDisabled = errors.New("ffi: inline ffi-eject mode requires CGO_ENABLED=1 (or purego fakecgo) for foreign calls")

// MaxArgs is the maximum number of positional arguments [Call] accepts.
const MaxArgs = 32

// Argument width codes for the widths mask of [CallWidths] and [CallFloatWidths].
// Position i's code occupies bits 2i and 2i+1, so position i has width w when
// widths has w<<(2*i). The zero code is a full 8-byte word, which makes a zero mask
// mean the same thing as [Call].
const (
	Width8 = 0 // 8-byte word: int64, uint64, pointer, double
	Width1 = 1 // 1 byte: int8, uint8, bool, char
	Width2 = 2 // 2 bytes: int16, uint16
	Width4 = 3 // 4 bytes: int32, uint32, float
)

// argWidth returns the size in bytes of position i as recorded in widths.
func argWidth(widths uint64, i int) int {
	code := widths >> (2 * uint(i)) & 3
	if code == Width8 {
		return 8
	}
	return 1 << (code - 1)
}

// validateCall enforces the argument contract shared by every [Call]/[CallFloat]
// implementation: fn non-zero, args non-nil, n in range, and floatMask and widths
// marking no position beyond n. It panics on violation. Keeping it in one place
// means the trampoline and windows/amd64 paths cannot drift.
func validateCall(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32, widths uint64) {
	if fn == 0 {
		panic("ffi: fn is zero")
	}
	if args == nil {
		panic("ffi: nil arguments")
	}
	if n < 0 || n > MaxArgs {
		panic("ffi: n out of range")
	}
	if n < 32 && floatMask>>uint(n) != 0 {
		panic("ffi: floatMask marks a position beyond n")
	}
	if n < 32 && widths>>(2*uint(n)) != 0 {
		panic("ffi: widths marks a position beyond n")
	}
}
