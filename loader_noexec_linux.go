// loader_noexec_linux.go checks whether a failed dlopen target resides on a
// filesystem mounted noexec.

//go:build (amd64 || arm64) && linux

package ffi

import (
	"errors"
	"syscall"
)

// checkNoexec wraps err with [ErrNoexec] when path resides on a filesystem
// mounted noexec. It returns err unchanged when the mount is exec-capable or
// statfs cannot inspect path.
func checkNoexec(path string, err error) error {
	if err == nil || path == "" || errors.Is(err, ErrNoexec) {
		return err
	}
	var st syscall.Statfs_t
	if statErr := syscall.Statfs(path, &st); statErr != nil {
		return err
	}
	return noexecWrap(path, int64(st.Flags), err)
}
