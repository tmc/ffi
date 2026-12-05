// loader_noexec.go provides Linux ST_NOEXEC diagnostics for shared library load
// failures, split so the flag check is testable on every platform.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd || windows)

package ffi

import (
	"errors"
	"fmt"
)

// ErrNoexec indicates that a shared library could not be loaded because it
// resides on a filesystem mounted noexec. On Linux, chmod can set execute bits
// while the mount flag still causes the kernel to refuse the PROT_EXEC mapping
// dlopen requires.
var ErrNoexec = errors.New("ffi: library is on a noexec filesystem")

// stNoexec is Linux's ST_NOEXEC / MS_NOEXEC mount flag in statfs(2) f_flags.
const stNoexec = 0x8

type noexecError struct {
	path string
	err  error
}

func (e *noexecError) Error() string {
	if e.path == "" {
		return fmt.Sprintf("library is on a noexec filesystem: %v", e.err)
	}
	return fmt.Sprintf("library %s is on a noexec filesystem: %v", e.path, e.err)
}

func (e *noexecError) Unwrap() error {
	return e.err
}

func (e *noexecError) Is(target error) bool {
	return target == ErrNoexec
}

// noexecWrap is the pure flag-inspection half of checkNoexec, split out so both
// exec and noexec branches are unit-testable on all platforms without a
// privileged noexec mount.
func noexecWrap(path string, flags int64, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrNoexec) {
		return err
	}
	if flags&stNoexec == 0 {
		return err
	}
	return &noexecError{path: path, err: err}
}
