//go:build ((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || windows

package ffi

import "testing"

// TestCall_Validation covers the shared argument contract enforced by
// validateCall on every platform: it must panic on a zero fn, nil args, an
// out-of-range n, and a floatMask marking a position beyond n.
func TestCall_Validation(t *testing.T) {
	var args [MaxArgs]uintptr
	cases := []struct {
		name string
		fn   func()
	}{
		{"zero fn", func() { Call(0, 1, &args, 0) }},
		{"nil args", func() { Call(1, 1, nil, 0) }},
		{"negative n", func() { Call(1, -1, &args, 0) }},
		{"n too large", func() { Call(1, MaxArgs+1, &args, 0) }},
		{"floatMask beyond n", func() { Call(1, 2, &args, 1<<4) }},
		{"more than 8 floats", func() { Call(1, 9, &args, 0x1FF) }},
		{"CallFloat zero fn", func() { CallFloat(0, 1, &args, 0) }},
		{"CallFloat nil args", func() { CallFloat(1, 1, nil, 0) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("Call with %s did not panic", c.name)
				}
			}()
			c.fn()
		})
	}
}
