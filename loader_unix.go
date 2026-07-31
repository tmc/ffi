// loader_unix.go translates LoadOption intents into a dlopen mode.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package ffi

import "github.com/ebitengine/purego"

// openLibrary opens path with the mode cfg asks for.
//
// purego exports only RTLD_LAZY, RTLD_NOW, RTLD_LOCAL and RTLD_GLOBAL, so
// RTLD_NODELETE — which [Transient] is the opt-out from — comes from rtldNodelete
// below, defined per GOOS by this package.
func openLibrary(path string, cfg loadConfig) (uintptr, error) {
	mode := purego.RTLD_NOW
	if cfg.lazy {
		mode = purego.RTLD_LAZY
	}
	if cfg.private {
		mode |= purego.RTLD_LOCAL
	} else {
		mode |= purego.RTLD_GLOBAL
	}
	if !cfg.transient {
		mode |= rtldNodelete
	}
	mode |= cfg.raw
	return purego.Dlopen(path, mode)
}
