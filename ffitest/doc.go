// Package ffitest is the conformance suite for the ffi call bridge.
//
// Every test here goes through the exported API — Call, CallFloat, MaxArgs, and
// the loader and reflection tiers — and touches no unexported identifier. That is
// a deliberate constraint rather than a stylistic one, and it buys three things.
//
// First, the suite is portable across copies of the bridge. ffi is consumed by
// source ejection (see cmd/ffi-eject), so a consumer's bridge is a copy that can
// drift. Because these tests name only exported identifiers, cmd/ffi-eject can
// emit them into an ejected package with the import path rewritten, and the copy
// is then checked behaviorally — does it still add fifteen arguments correctly,
// still return floats in the right register, still survive reentrant dispatch —
// rather than only by comparing hashes against upstream. A hash tells you a file
// changed; this tells you whether the change broke anything.
//
// Second, it makes the public surface prove itself. A test that cannot be written
// without reaching for an unexported name is evidence of a gap in the exported
// API, and the package boundary turns that from a judgment call into a compile
// error.
//
// Third, it gives the deliberately unsound code somewhere to live.
// TestNoescapeProbe_KeepAliveOnlyUnsound exists to demonstrate that a post-call
// runtime.KeepAlive does not prevent movement, so it must keep doing the thing
// cmd/ffivet exists to reject. Separating it from the library means ffivet's
// strict default can be a clean gate on ffi itself.
//
// The white-box remainder is deliberately small: abi_layout_test.go stays in
// package ffi because it asserts the memory layout of the unexported syscallArgs
// struct and the address of the syscallXABI0 trampoline, which is exactly the
// kind of check that has no business being portable.
package ffitest
