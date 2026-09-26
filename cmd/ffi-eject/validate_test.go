package main

import (
	"strings"
	"testing"
)

// TestFlagRulesRejectExamples walks flagRules and checks each rule both fires on
// the options value it carries and produces a message naming the flags involved.
//
// The point of the table is that this test grows with it. Every rule the chain of
// ifs used to hold needed a hand-written test, and the rules nobody wrote one for
// are the ones that regressed; a rule appended here is covered the moment it
// exists. The example is stored beside the predicate for the same reason — a test
// case in another file drifts from the rule it tests, one in the same struct
// literal cannot.
func TestFlagRulesRejectExamples(t *testing.T) {
	for _, r := range flagRules {
		// Named by the rule's own message, since two rules can be about the same
		// pair of flags (-prefix is rejected in linkname mode and required in
		// inline mode) and "-prefix+-mode#01" names neither of them.
		name, _, _ := strings.Cut(r.why, ";")
		t.Run(name, func(t *testing.T) {
			if len(r.flags) == 0 {
				t.Fatal("rule names no flags, so its message cannot be checked")
			}
			o := r.example
			o.out = t.TempDir() // -o is required, and every rule is about something else.

			if !r.bad(o) {
				t.Fatalf("rule predicate does not fire on its own example %+v", o)
			}
			err := o.validate()
			if err == nil {
				t.Fatalf("validate accepted %+v, want rejection: %s", o, r.why)
			}
			for _, flag := range r.flags {
				if !strings.Contains(err.Error(), flag) {
					t.Errorf("rejection does not name %s, so it does not say what to change: %v", flag, err)
				}
			}
		})
	}
}

// TestFlagRulesAcceptLegalCombinations checks the rules reject only what they mean
// to. A predicate written slightly too wide refuses a configuration that works,
// which the walking test above cannot see: it only ever asks whether rejections
// happen, never whether they happen too often.
func TestFlagRulesAcceptLegalCombinations(t *testing.T) {
	legal := []struct {
		name string
		o    options
	}{
		{"linkname", options{mode: "linkname"}},
		{"linkname_loader", options{mode: "linkname", withLoader: true}},
		{"linkname_register", options{mode: "linkname", withRegister: true}},
		{"linkname_loader_register", options{mode: "linkname", withLoader: true, withRegister: true}},
		{"linkname_wrappers", options{mode: "linkname", withWrappers: true, callgenConfig: "m.json"}},
		{"linkname_verify", options{mode: "linkname", verify: true}},
		{"inline", options{mode: "inline", prefix: "x_"}},
		{"inline_target", options{mode: "inline", prefix: "x_", targets: "darwin/arm64"}},
		{"inline_patch", options{mode: "inline", prefix: "x_", patchDir: "./p"}},
		{"inline_fakecgo", options{mode: "inline", prefix: "x_", withFakecgo: true}},
		{"inline_errno", options{mode: "inline", prefix: "x_", withErrno: true}},
		{"inline_errno_patch_target", options{mode: "inline", prefix: "x_", withErrno: true, patchDir: "./p", targets: "linux/arm64"}},
		{"inline_fakecgo_target_patch", options{mode: "inline", prefix: "x_", withFakecgo: true, targets: "darwin/arm64", patchDir: "./p"}},
		{"inline_no_conformance", options{mode: "inline", prefix: "x_"}},
	}
	for _, tc := range legal {
		t.Run(tc.name, func(t *testing.T) {
			o := tc.o
			o.out = t.TempDir()
			if err := o.validate(); err != nil {
				t.Errorf("validate refused a legal combination: %v", err)
			}
		})
	}
}
