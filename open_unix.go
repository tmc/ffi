// Open/Sym/Close on the Unix targets delegate to purego's dlfcn wrappers. purego
// does not provide these on Windows (see open_windows.go), so ffi offers one
// cross-platform loader over both.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffi

import "github.com/ebitengine/purego"

// Open loads the shared library at path and returns a handle for [Sym]. It is a
// cross-platform loader: on Unix it uses purego's dlopen with RTLD_NOW|RTLD_GLOBAL;
// on Windows it uses LoadLibrary. Balance each Open with a [Close].
func Open(path string) (uintptr, error) {
	h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return 0, checkNoexec(path, err)
	}
	return h, nil
}

// Sym returns the address of the symbol name in the library handle, suitable as
// the fn argument to [Call].
func Sym(handle uintptr, name string) (uintptr, error) {
	return purego.Dlsym(handle, name)
}

// Close releases a handle returned by [Open]. Every address [Sym] resolved from
// that handle becomes dangling: the library may be unmapped, and a later [Call]
// through such an address jumps into memory the process no longer owns. Nothing
// catches that — a stale address is non-zero, so validateCall accepts it, and the
// result is a crash with no Go-level diagnostic. The caller must ensure no call
// through a symbol of this handle is in flight or still to come.
func Close(handle uintptr) error {
	return purego.Dlclose(handle)
}
