//go:build windows

package ffitest

import (
	"math"
	"testing"

	"github.com/tmc/ffi"
)

// loadUCRT loads ucrtbase.dll (the Universal CRT, present on modern Windows) and
// resolves name through ffi's own cross-platform loader. It avoids needing a C
// compiler in CI: the tests call well-known libm exports directly.
func loadUCRT(t *testing.T, name string) uintptr {
	t.Helper()
	h, err := ffi.Open("ucrtbase.dll")
	if err != nil {
		t.Skipf("ucrtbase.dll not available: %v", err)
	}
	proc, err := ffi.Sym(h, name)
	if err != nil {
		t.Fatalf("ffi.Sym(%s): %v", name, err)
	}
	return proc
}

// TestCallFloat_Pow calls double pow(double, double): float arguments and a float
// return, the case purego.SyscallN cannot express and the README's motivating
// example.
func TestCallFloat_Pow(t *testing.T) {
	pow := loadUCRT(t, "pow")
	var args [ffi.MaxArgs]uintptr
	args[0] = uintptr(math.Float64bits(2))
	args[1] = uintptr(math.Float64bits(10))
	// pow(2, 10) = 1024
	_, rf1 := ffi.CallFloat(pow, 2, &args, 0b11)
	if got := math.Float64frombits(uint64(rf1)); got != 1024 {
		t.Fatalf("pow(2,10) = %v, want 1024", got)
	}
}

// TestCall_Ldexp calls double ldexp(double x, int exp): a float in slot 1 and an
// int in slot 2. This specifically exercises the positional case a wrong Win64
// implementation gets backwards (float slot vs integer slot).
func TestCall_Ldexp(t *testing.T) {
	ldexp := loadUCRT(t, "ldexp")
	var args [ffi.MaxArgs]uintptr
	args[0] = uintptr(math.Float64bits(1.5))
	args[1] = 3 // integer exponent
	// ldexp(1.5, 3) = 1.5 * 2^3 = 12
	_, rf1 := ffi.CallFloat(ldexp, 2, &args, 0b01)
	if got := math.Float64frombits(uint64(rf1)); got != 12 {
		t.Fatalf("ldexp(1.5,3) = %v, want 12", got)
	}
}

// TestCall_ZeroAllocWindows asserts the windows/amd64 syscall.SyscallN path stays
// allocation-free when slicing the fixed argument array.
func TestCall_ZeroAllocWindows(t *testing.T) {
	pow := loadUCRT(t, "pow")
	var args [ffi.MaxArgs]uintptr
	args[0] = uintptr(math.Float64bits(2))
	args[1] = uintptr(math.Float64bits(3))
	allocs := testing.AllocsPerRun(1000, func() {
		ffi.CallFloat(pow, 2, &args, 0b11)
	})
	if allocs != 0 {
		t.Fatalf("ffi.CallFloat = %v allocs/op, want 0", allocs)
	}
}
