// This file is intentionally almost empty. A package that declares a body-less
// function for a //go:linkname pull (runtime_cgocall in dispatch_purego.go) must
// contain at least one assembly file, or the compiler rejects the missing body.
// This stub satisfies that requirement without defining anything. Its build tag
// must match dispatch_purego.go.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd) || (windows && arm64)
