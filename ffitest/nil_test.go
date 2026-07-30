//go:build ((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || windows

package ffitest

import (
	"testing"

	"github.com/tmc/ffi"
)

// TestCall_Validation covers the shared argument contract enforced by
// validateCall on every platform: it must panic on a zero fn, nil args, an
// out-of-range n, and a floatMask marking a position beyond n.
func TestCall_Validation(t *testing.T) {
	var args [ffi.MaxArgs]uintptr
	cases := []struct {
		name string
		fn   func()
	}{
		{"zero fn", func() { ffi.Call(0, 1, &args, 0) }},
		{"nil args", func() { ffi.Call(1, 1, nil, 0) }},
		{"negative n", func() { ffi.Call(1, -1, &args, 0) }},
		{"n too large", func() { ffi.Call(1, ffi.MaxArgs+1, &args, 0) }},
		{"floatMask beyond n", func() { ffi.Call(1, 2, &args, 1<<4) }},
		{"more than 8 floats", func() { ffi.Call(1, 9, &args, 0x1FF) }},
		{"ffi.CallFloat zero fn", func() { ffi.CallFloat(0, 1, &args, 0) }},
		{"ffi.CallFloat nil args", func() { ffi.CallFloat(1, 1, nil, 0) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("ffi.Call with %s did not panic", c.name)
				}
			}()
			c.fn()
		})
	}
}
