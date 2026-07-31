// rtldNodelete carries the RTLD_NODELETE value purego does not export.
//
// purego defines only RTLD_LAZY, RTLD_NOW, RTLD_LOCAL and RTLD_GLOBAL, so any other
// dlopen flag has to be supplied per GOOS by this package. That is error-prone in a
// specific way worth stating: the same numeric value means different things on
// different systems — Darwin's RTLD_GLOBAL is 0x8, which on glibc is RTLD_DEEPBIND —
// so a constant copied from the wrong header does not fail to build, it silently
// requests another flag. Each value is transcribed from that platform's own dlfcn.h,
// and platforms whose value could not be verified get zero rather than a guess.
//
// Darwin: /usr/include/dlfcn.h, RTLD_NODELETE 0x80.

//go:build (amd64 || arm64) && darwin

package ffi

const rtldNodelete = 0x80
