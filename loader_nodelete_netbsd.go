// See loader_nodelete_darwin.go for why this constant lives here per GOOS.
//
// NetBSD documents RTLD_NODELETE in dlopen(3) but its numeric value could not be
// verified from a NetBSD header, and the BSDs do not agree — FreeBSD uses 0x01000
// while OpenBSD uses 0x400 — so a value copied from a sibling would be a guess that
// silently requests some other flag. Zero instead: [Transient] is a no-op here and
// every load behaves as transient, which is what this package did before the flag
// existed. Replace with the real value once someone can read NetBSD's dlfcn.h.

//go:build (amd64 || arm64) && netbsd

package ffi

const rtldNodelete = 0
