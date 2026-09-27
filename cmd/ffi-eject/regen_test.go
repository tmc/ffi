package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// regenExempt lists options fields that must NOT appear in the regenerate command.
//
// -src and -mod resolve where to read from and vary by checkout, so baking one
// checkout's paths into a banner other people read is worse than omitting them.
// -purego-version is already on its own banner line. -n and -verify do not write
// the files the banner is in.
var regenExempt = map[string]bool{
	"src":           true,
	"mod":           true,
	"puregoVersion": true,
	"dryRun":        true,
	"verify":        true,
}

// TestRegenCommandNamesEveryFileAffectingFlag checks the provenance banner's
// regenerate line reproduces the tree it is stamped into.
//
// The banner tells a reader "re-run this command with -verify", and the doc
// comment on -verify makes that the supported way to gate CI on drift. A flag
// missing from the line therefore does not merely mislead: the command a
// consumer copies out of their own tree regenerates a DIFFERENT eject, and
// -verify reports drift that is really the banner being wrong. -target, -patch
// and -with-fakecgo were all missing this way.
//
// The field names come from reflection and the mutations from regenSetters, so a
// field added to options with no entry in either map fails this test rather than
// being silently skipped — a list of flags maintained by hand is exactly the
// thing that was already out of date. The setters are written out because
// options' fields are unexported and reflect cannot assign them.
func TestRegenCommandNamesEveryFileAffectingFlag(t *testing.T) {
	base := options{out: "internal/ffi", pkg: "ffi", mode: "linkname", withConformance: true}

	t.Run("everyFieldIsClassified", func(t *testing.T) {
		fields := reflect.TypeOf(base)
		for i := range fields.NumField() {
			name := fields.Field(i).Name
			if !regenExempt[name] && regenSetters[name] == nil {
				t.Errorf("options.%s is neither exempt nor mutated: add it to regenSetters "+
					"if it changes the emitted files, or to regenExempt if it does not", name)
			}
		}
	})

	for name, set := range regenSetters {
		t.Run(name, func(t *testing.T) {
			// Compare against the field's own prerequisite rather than the shared
			// baseline: -callgen-config is only legal with -with-wrappers, and
			// against the bare baseline the wrappers flag alone would change the
			// command, so the subtest would pass with -callgen-config dropped.
			before := base
			if prereq := regenPrereq[name]; prereq != nil {
				prereq(&before)
			}
			baseline := regenCommand(before)

			mutated := before
			set(&mutated)
			if got := regenCommand(mutated); got == baseline {
				t.Errorf("setting options.%s did not change the regenerate command:\n%s\n"+
					"the banner would tell a reader to run a command that rebuilds a different tree", name, got)
			}
		})
	}
}

// regenSetters gives each file-affecting options field a value that must show up
// in the regenerate command.
var regenSetters = map[string]func(*options){
	"out":             func(o *options) { o.out = "other/ffi" },
	"pkg":             func(o *options) { o.pkg = "other" },
	"mode":            func(o *options) { o.mode = "inline" },
	"prefix":          func(o *options) { o.prefix = "x_" },
	"patchDir":        func(o *options) { o.patchDir = "./p" },
	"withErrno":       func(o *options) { o.withErrno = true },
	"targets":         func(o *options) { o.targets = "darwin/arm64" },
	"withWrappers":    func(o *options) { o.withWrappers = true },
	"callgenConfig":   func(o *options) { o.callgenConfig = "m.json" },
	"withLoader":      func(o *options) { o.withLoader = true },
	"withConformance": func(o *options) { o.withConformance = false },
	"withRegister":    func(o *options) { o.withRegister = true },
	"withFakecgo":     func(o *options) { o.withFakecgo = true },
	"withCallbacks":   func(o *options) { o.withCallbacks = true },
	"maxCallbacks":    func(o *options) { o.maxCallbacks = 64 },
}

// regenPrereq holds the flags a field cannot be set without.
var regenPrereq = map[string]func(*options){
	"callgenConfig": func(o *options) { o.withWrappers = true },
	// -max-callbacks sizes the generated table and is meaningless without the
	// flag that emits it, so the baseline it is compared against is a
	// default-sized -with-callbacks eject rather than one with no callbacks.
	"maxCallbacks": func(o *options) { o.withCallbacks = true; o.maxCallbacks = defaultMaxCallbacks },
}

func TestRelToMod(t *testing.T) {
	mod := t.TempDir()
	t.Chdir(mod)
	outside := filepath.Join(filepath.Dir(mod), "elsewhere")
	tests := []struct {
		name, path, want string
	}{
		{"relative inside", "internal/ffi", "internal/ffi"},
		{"absolute inside", filepath.Join(mod, "internal", "ffi"), "internal/ffi"},
		{"relative outside", "../elsewhere", outside},
		{"absolute outside", outside, outside},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := relToMod(options{mod: mod}, tt.path); got != tt.want {
				t.Errorf("relToMod(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
	// A subdirectory of the module as the working directory, as when ffi-eject
	// runs from somewhere other than the module root.
	sub := filepath.Join(mod, "cmd")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	if got, want := relToMod(options{mod: mod}, "../internal/ffi"), "internal/ffi"; got != want {
		t.Errorf("from a subdirectory: relToMod(../internal/ffi) = %q, want %q", got, want)
	}
}
