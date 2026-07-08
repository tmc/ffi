// Open/Sym/Close on Windows use the standard library's dynamic-loading calls.
// purego does not provide Dlopen/Dlsym on Windows, so ffi supplies the same
// cross-platform loader here as on Unix (see open_unix.go). Only the standard
// library is used — no new dependency and no purego coupling on this path.

//go:build windows

package ffi

import "syscall"

// Open loads the shared library at path and returns a handle for [Sym]. On Windows
// it uses LoadLibrary. Balance each Open with a [Close].
func Open(path string) (uintptr, error) {
	h, err := syscall.LoadLibrary(path)
	return uintptr(h), err
}

// Sym returns the address of the symbol name in the library handle, suitable as
// the fn argument to [Call].
func Sym(handle uintptr, name string) (uintptr, error) {
	return syscall.GetProcAddress(syscall.Handle(handle), name)
}

// Close releases a handle returned by [Open].
func Close(handle uintptr) error {
	return syscall.FreeLibrary(syscall.Handle(handle))
}
