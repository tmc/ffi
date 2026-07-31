// loader_windows.go supplies the platform half of the loader tier on Windows, where
// LoadLibrary takes no mode: every LoadOption is advisory here.

//go:build (amd64 || arm64) && windows

package ffi

import "errors"

// processHandle has no meaning on Windows: GetProcAddress takes a module handle and
// there is no pseudo-handle standing for "every loaded module". It is zero so that
// [Library.Handle] has something to return, and symProcess reports the absence
// rather than passing the zero to GetProcAddress, which would fail obscurely.
const processHandle = uintptr(0)

// symProcess reports that Windows has no process-wide symbol scope.
//
// The equivalent would be to enumerate the loaded modules with
// K32EnumProcessModules and call GetProcAddress on each, which is a genuine
// implementation of the same semantics — but it is untestable from here, and this
// package has no Windows CI to catch it being wrong. An honest error beats loader
// code that has never run.
func symProcess(name string) (uintptr, error) {
	return 0, errors.New("ffi: Process: Windows has no process-wide symbol scope; Load the providing module and use its Sym")
}

// openLibrary opens path. cfg is accepted and ignored: Windows has no equivalent of
// the dlopen mode word. Binding is always eager, there is no process-wide symbol
// scope to join or decline, and an image stays mapped until its reference count
// falls to zero — which makes the default [Transient]-off behavior the native one
// rather than something this package has to request.
func openLibrary(path string, cfg loadConfig) (uintptr, error) {
	return Open(path)
}
