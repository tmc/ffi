package ffitest

// linuxErrno reports whether Call's r3 carries errno on linux. It does not with
// stock purego's trampoline, which stores 0 there. ffi-eject -with-errno patches
// the trampoline it vendors to capture errno, and emits a copy of this file that
// sets linuxErrno to true in place of this one.
const linuxErrno = false
