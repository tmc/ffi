// This file is intentionally almost empty. A package that declares a body-less
// function for a //go:linkname pull (runtime_cgocall in ffi.go) must contain at
// least one assembly file, or the compiler rejects the missing body. This stub
// satisfies that requirement without defining anything.

//go:build !386 && !arm && !ppc64le && (darwin || freebsd || linux || netbsd)
