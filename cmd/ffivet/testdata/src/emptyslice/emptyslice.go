package emptyslice

import (
	"runtime"
	"unsafe"
)

// Dummy FFI functions to simulate call targets
func Call1(fn uintptr, a1 uintptr) uintptr { return 0 }

// Shape 1: Bare &s[0] on a parameter without a length check (TRUE POSITIVE)
func UnguardedParameter(fn uintptr, s []byte) {
	Call1(fn, uintptr(unsafe.Pointer(&s[0]))) // want "indexing element of Go slice without a dominating length check"
}

// Shape 2: &s[0] inside a closure passed to C without a length check (TRUE POSITIVE)
func UnguardedClosure(fn uintptr, s []byte) {
	cb := func() {
		Call1(fn, uintptr(unsafe.Pointer(&s[0]))) // want "indexing element of Go slice without a dominating length check"
	}
	cb()
}

// Shape 3: Length check guards a DIFFERENT slice than the one indexed (TRUE POSITIVE / UNGUARDED)
func MismatchedLengthGuard(fn uintptr, s []byte, other []byte) {
	if len(other) > 0 {
		Call1(fn, uintptr(unsafe.Pointer(&s[0]))) // want "indexing element of Go slice without a dominating length check"
	}
}

// Precision Trap Fixture: Composite literal reassigned/truncated before use (TRUE POSITIVE)
func PrecisionTrapReassigned(fn uintptr) {
	s := []byte{1, 2}
	s = s[:0]
	Call1(fn, uintptr(unsafe.Pointer(&s[0]))) // want "indexing element of Go slice without a dominating length check"
}

// Closure Mutated Fixture: Closure clears slice variable before launder site (TRUE POSITIVE)
func ClosureMutated(fn uintptr) {
	s := []byte{1, 2}
	clear := func() { s = nil }
	clear()
	Call1(fn, uintptr(unsafe.Pointer(&s[0]))) // want "indexing element of Go slice without a dominating length check"
}

// Outer Defined Inner Shadowed Fixture: Closure parameter shadows outer non-empty slice (TRUE POSITIVE)
func OuterDefinedInnerShadowed(fn uintptr) {
	s := []byte{1, 2}
	_ = s
	f := func(s []byte) {
		Call1(fn, uintptr(unsafe.Pointer(&s[0]))) // want "indexing element of Go slice without a dominating length check"
	}
	f(nil)
}

// Shape A: Length check followed by reassignment/truncation inside if body (TRUE POSITIVE)
func ShapeAReassignedInIf(fn uintptr, s []byte) {
	if len(s) > 0 {
		s = s[:0]
		Call1(fn, uintptr(unsafe.Pointer(&s[0]))) // want "indexing element of Go slice without a dominating length check"
	}
}

// Shape B: Length check followed by reassignment to another slice inside if body (TRUE POSITIVE)
func ShapeBReassignedInIf(fn uintptr, s []byte, other []byte) {
	if len(s) > 0 {
		s = other
		Call1(fn, uintptr(unsafe.Pointer(&s[0]))) // want "indexing element of Go slice without a dominating length check"
	}
}

// Shape C: Guarded closure stashed, then s reassigned outside if (TRUE POSITIVE)
func ShapeCClosureStashedReassigned(fn uintptr, s []byte) {
	var stash func()
	if len(s) > 0 {
		stash = func() {
			Call1(fn, uintptr(unsafe.Pointer(&s[0]))) // want "indexing element of Go slice without a dominating length check"
		}
	}
	s = s[:0]
	if stash != nil {
		stash()
	}
}

// Shape D: Guarded launder in go func, then s reassigned outside if (TRUE POSITIVE)
func ShapeDGoFuncReassigned(fn uintptr, s []byte) {
	if len(s) > 0 {
		go func() {
			Call1(fn, uintptr(unsafe.Pointer(&s[0]))) // want "indexing element of Go slice without a dominating length check"
		}()
	}
	s = s[:0]
}

// Guarded Case 1: Early return if len(s) == 0 (GUARDED - CLEAN)
func EarlyReturnGuarded(fn uintptr, s []byte) {
	if len(s) == 0 {
		return
	}
	Call1(fn, uintptr(unsafe.Pointer(&s[0])))
}

// Guarded Case 2: Enclosing if len(s) > 0 (GUARDED - CLEAN)
func EnclosedIfGuarded(fn uintptr, s []byte) {
	if len(s) > 0 {
		Call1(fn, uintptr(unsafe.Pointer(&s[0])))
	}
}

// Guarded Case 3: Enclosing range loop (GUARDED - CLEAN)
func RangeLoopGuarded(fn uintptr, s []byte) {
	for range s {
		Call1(fn, uintptr(unsafe.Pointer(&s[0])))
		break
	}
}

// Guarded Case 4: runtime.Pinner with early return guard (GUARDED - CLEAN)
func PinnerGuarded(s []byte) {
	if len(s) == 0 {
		return
	}
	var p runtime.Pinner
	p.Pin(&s[0])
	defer p.Unpin()
}

// Guarded Case 5: Single-assignment non-empty composite literal (GUARDED - CLEAN)
func NonEmptyCompositeLiteral(fn uintptr) {
	s := []byte{1, 2, 3}
	Call1(fn, uintptr(unsafe.Pointer(&s[0])))
}

// Guarded Case 6: Single-assignment append with element (GUARDED - CLEAN)
func AppendWithElement(fn uintptr, name string) {
	b := append([]byte(name), 0)
	Call1(fn, uintptr(unsafe.Pointer(&b[0])))
}

// Guarded Case 7: Launder inside closure with outer non-empty slice definition (GUARDED - CLEAN)
func LaunderInClosure(fn uintptr) {
	s := []byte{1, 2}
	f := func() {
		Call1(fn, uintptr(unsafe.Pointer(&s[0])))
	}
	f()
}

// Guarded Case 8: Enclosing outer if len(s) > 0 guarding closure launder site (GUARDED - CLEAN)
func OuterIfGuardedClosure(fn uintptr, s []byte) {
	if len(s) > 0 {
		f := func() {
			Call1(fn, uintptr(unsafe.Pointer(&s[0])))
		}
		f()
	}
}
