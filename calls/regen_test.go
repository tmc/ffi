// Drift guard: regenerating calls.go must reproduce the committed file byte for
// byte. This turns "someone hand-edited a generated file" and "someone changed the
// generator without regenerating" into a test failure rather than a latent bug — the
// exact class that let 62 wrappers silently lose their //go:uintptrescapes directive
// once. It only runs the generator and diffs bytes, so unlike the C-fixture tests it
// carries no cc build tag and runs on every platform go test reaches.

package calls

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestGeneratedFileUpToDate regenerates calls.go into a temp file with the same
// command the go:generate directive uses, and fails if it differs from the
// committed calls.go.
func TestGeneratedFileUpToDate(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("go toolchain not available: %v", err)
	}

	want, err := os.ReadFile("calls.go")
	if err != nil {
		t.Fatalf("read committed calls.go: %v", err)
	}

	out := filepath.Join(t.TempDir(), "calls.go")
	// Mirror calls/gen.go's go:generate directive: run the generator from the
	// cmd/ffi-callgen module and write to out.
	cmd := exec.Command("go", "run", "-C", "../cmd/ffi-callgen", ".", "-o", out)
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("regenerate calls.go: %v\n%s", err, msg)
	}

	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read regenerated calls.go: %v", err)
	}

	if string(got) != string(want) {
		t.Fatalf("calls.go is out of date: regenerating it produces a different file.\n" +
			"Run `go generate ./calls/` and commit the result.")
	}
}
