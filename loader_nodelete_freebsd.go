// See loader_nodelete_darwin.go for why this constant lives here per GOOS.
//
// FreeBSD: include/dlfcn.h, RTLD_NODELETE 0x01000 ("Do not remove members").

//go:build (amd64 || arm64) && freebsd

package ffi

const rtldNodelete = 0x01000
