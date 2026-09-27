package main

import (
	"os/exec"
	"testing"
)

// TestEjectGofmtClean checks that every file an eject writes is gofmt-clean in
// both modes. Consumers cannot reformat the output without breaking -verify.
func TestEjectGofmtClean(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	for _, mode := range []string{"linkname", "inline"} {
		t.Run(mode, func(t *testing.T) {
			o := patchOptions(t, newPatchModule(t), "")
			o.mode = mode
			if mode == "linkname" {
				o.prefix = ""
			}
			o.withConformance = true
			if err := run(o); err != nil {
				t.Fatalf("eject: %v", err)
			}
			out, err := exec.Command("gofmt", "-l", o.out).CombinedOutput()
			if err != nil {
				t.Fatalf("gofmt: %v\n%s", err, out)
			}
			if len(out) > 0 {
				t.Errorf("ejected files are not gofmt-clean:\n%s", out)
			}
		})
	}
}
