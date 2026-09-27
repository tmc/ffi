package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestEjectInWorkspace checks that an eject into a module that is one of several
// in a go.work resolves the ejected package's import path from that module.
func TestEjectInWorkspace(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	for _, mode := range []string{"linkname", "inline"} {
		t.Run(mode, func(t *testing.T) {
			mod := newPatchModule(t)
			other := filepath.Join(t.TempDir(), "other")
			writeFile(t, filepath.Join(other, "go.mod"), "module example.com/other\n\ngo 1.23\n")
			work := filepath.Join(filepath.Dir(mod), "go.work")
			writeFile(t, work, "go 1.23\n\nuse (\n\t"+mod+"\n\t"+other+"\n)\n")
			t.Setenv("GOWORK", work)

			o := patchOptions(t, mod, "")
			o.mode = mode
			if mode == "linkname" {
				o.prefix = ""
			}
			o.withConformance = true
			if err := run(o); err != nil {
				t.Fatalf("eject: %v", err)
			}
			got := readFile(t, filepath.Join(o.out, "conformance_call_test.go"))
			if !strings.Contains(got, `"example.com/patched/internal/ffi"`) {
				t.Errorf("conformance suite does not import example.com/patched/internal/ffi:\n%s", firstLines(got, 20))
			}

		})
	}
}
