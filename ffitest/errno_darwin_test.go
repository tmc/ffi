//go:build (amd64 || arm64) && darwin

package ffitest

import (
	"testing"

	"github.com/tmc/ffi"
)

// srcSetErrno sets errno to a known value and reports failure the way a libc
// wrapper does, so the errno slot has a value the test can name exactly.
const srcSetErrno = `
#include <errno.h>
#include <stdint.h>
int64_t set_errno(int64_t v){
    errno = (int)v;
    return -1;
}`

// TestCall_ErrnoIsNarrowed pins the darwin errno slot to 32 bits. purego's
// trampoline reads errno with an 8-byte load through the int* that __error()
// returns, so the upper half of the slot is unrelated thread-local memory and
// differs from call to call; before Call narrowed it, a caller testing r3 != 0
// saw a nonzero value even on success. Comparing the whole uintptr, not
// uint32(r3), is what makes this a regression test rather than a restatement of
// the bug.
func TestCall_ErrnoIsNarrowed(t *testing.T) {
	fn := buildSym(t, srcSetErrno, "set_errno")
	for _, want := range []uintptr{2, 0, 22} {
		var args [ffi.MaxArgs]uintptr
		args[0] = want
		// Repeated because the garbage half varied per call, not per program.
		for i := 0; i < 8; i++ {
			r1, _, r3 := ffi.Call(fn, 1, &args, 0)
			if int64(r1) != -1 {
				t.Fatalf("set_errno(%d) = %d, want -1", want, int64(r1))
			}
			if r3 != want {
				t.Fatalf("ffi.Call errno slot = %#016x, want %#x (upper 32 bits not narrowed)", r3, want)
			}
		}
	}
}
