//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd || windows)

package ffi

import (
	"errors"
	"strings"
	"testing"
)

func TestNoexecWrap(t *testing.T) {
	baseErr := errors.New("dlopen: failed to map segment from shared object")

	t.Run("nil error", func(t *testing.T) {
		if got := noexecWrap("/tmp/libfoo.so", stNoexec, nil); got != nil {
			t.Fatalf("noexecWrap(nil) = %v, want nil", got)
		}
	})

	t.Run("exec mount", func(t *testing.T) {
		got := noexecWrap("/usr/lib/libfoo.so", 0, baseErr)
		if got != baseErr {
			t.Fatalf("noexecWrap(flags=0) = %v, want original error", got)
		}
		if errors.Is(got, ErrNoexec) {
			t.Fatal("exec mount error unexpectedly matches ErrNoexec")
		}
	})

	t.Run("noexec mount", func(t *testing.T) {
		got := noexecWrap("/tmp/libfoo.so", stNoexec|0x1000, baseErr)
		if !errors.Is(got, ErrNoexec) {
			t.Fatalf("errors.Is(%v, ErrNoexec) = false, want true", got)
		}
		if !errors.Is(got, baseErr) {
			t.Fatalf("errors.Is(%v, baseErr) = false, want true", got)
		}
		if errors.Unwrap(got) != baseErr {
			t.Fatalf("errors.Unwrap(%v) = %v, want %v", got, errors.Unwrap(got), baseErr)
		}
		if !strings.Contains(got.Error(), "/tmp/libfoo.so") || !strings.Contains(got.Error(), "noexec") {
			t.Fatalf("unexpected error text: %q", got.Error())
		}
	})

	t.Run("empty path", func(t *testing.T) {
		got := noexecWrap("", stNoexec, baseErr)
		if !errors.Is(got, ErrNoexec) {
			t.Fatalf("errors.Is(%v, ErrNoexec) = false, want true", got)
		}
		if !strings.Contains(got.Error(), "noexec") {
			t.Fatalf("unexpected error text: %q", got.Error())
		}
	})

	t.Run("idempotent", func(t *testing.T) {
		once := noexecWrap("/tmp/libfoo.so", stNoexec, baseErr)
		twice := noexecWrap("/tmp/libfoo.so", stNoexec, once)
		if twice != once {
			t.Fatalf("second wrap changed error: %v vs %v", twice, once)
		}
	})
}
