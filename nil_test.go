//go:build !386 && !arm && !ppc64le && (darwin || freebsd || linux || netbsd)

package ffi

import "testing"

func TestCallN_NilPanics(t *testing.T) {
	var ints [MaxArgs]uintptr
	var floats [8]uintptr
	cases := []struct {
		name string
		fn   func()
	}{
		{"zero fn", func() { CallN(0, &ints, &floats, 0) }},
		{"nil ints", func() { CallN(1, nil, &floats, 0) }},
		{"nil floats", func() { CallN(1, &ints, nil, 0) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("CallN with %s did not panic", c.name)
				}
			}()
			c.fn()
		})
	}
}
