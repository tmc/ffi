// Package ignoredirective exercises //ffivet:ignore. The analyzer is a lint over a
// contract it cannot fully see — a pointer's provenance may be documented rather
// than derivable — so it needs an escape hatch. The hatch is deliberately not free:
// a directive without a reason suppresses nothing and is itself reported.
package ignoredirective

import "unsafe"

func Call1(fn uintptr, a1 uintptr) uintptr { return 0 }

// unsuppressed: the baseline. Without a directive this is a diagnostic, which is
// what makes every "clean" case below meaningful rather than vacuous.
func unsuppressed(fn uintptr, p *byte) {
	u := uintptr(unsafe.Pointer(p)) // want `without keeping it alive`
	Call1(fn, u)
}

// trailingDirective: the directive trails the offending line.
func trailingDirective(fn uintptr, p *byte) {
	u := uintptr(unsafe.Pointer(p)) //ffivet:ignore p is C-allocated, see Alloc's doc
	Call1(fn, u)
}

// precedingDirective: the directive sits on its own line above. Long launder
// expressions do not leave room for a trailing comment.
func precedingDirective(fn uintptr, p *byte) {
	//ffivet:ignore p is C-allocated, see Alloc's doc
	u := uintptr(unsafe.Pointer(p))
	Call1(fn, u)
}

// reasonlessDirective: a bare directive is reported and suppresses nothing, so the
// laundering below is still flagged. Silencing the analyzer should cost a sentence.
func reasonlessDirective(fn uintptr, p *byte) {
	u := uintptr(unsafe.Pointer(p)) /* want `needs a reason` `without keeping it alive` */ //ffivet:ignore
	Call1(fn, u)
}

// directiveDoesNotLeakForward: a directive covers its own line and the next, not the
// rest of the function. A suppression with unbounded scope would silence findings
// nobody reviewed.
func directiveDoesNotLeakForward(fn uintptr, p, q *byte) {
	//ffivet:ignore p is C-allocated
	u := uintptr(unsafe.Pointer(p))
	Call1(fn, u)

	v := uintptr(unsafe.Pointer(q)) // want `without keeping it alive`
	Call1(fn, v)
}

// unrelatedComment: an ordinary comment mentioning the directive's name in prose
// must not suppress anything. Only the exact //ffivet:ignore prefix counts.
func unrelatedComment(fn uintptr, p *byte) {
	// we could add a ffivet:ignore here but the pointer really is Go memory
	u := uintptr(unsafe.Pointer(p)) // want `without keeping it alive`
	Call1(fn, u)
}
