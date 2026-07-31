// See loader_nodelete_darwin.go for why this constant lives here per GOOS.
//
// glibc: bits/dlfcn.h, RTLD_NODELETE 0x01000.

//go:build (amd64 || arm64) && linux

package ffi

const rtldNodelete = 0x01000
