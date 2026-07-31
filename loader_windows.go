// loader_windows.go supplies the platform half of the loader tier on Windows, where
// LoadLibrary takes no mode: every LoadOption is advisory here.

//go:build (amd64 || arm64) && windows

package ffi

// openLibrary opens path. cfg is accepted and ignored: Windows has no equivalent of
// the dlopen mode word. Binding is always eager, there is no process-wide symbol
// scope to join or decline, and an image stays mapped until its reference count
// falls to zero — which makes the default [Transient]-off behavior the native one
// rather than something this package has to request.
func openLibrary(path string, cfg loadConfig) (uintptr, error) {
	return Open(path)
}
