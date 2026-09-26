package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// gateTest is a table-driven test of the emitted checkPurego, run in the package
// the gate is emitted into. It lives here as a string because the function under
// test exists only as ffi-eject output: testing that output, rather than a copy of
// its logic, is what keeps the two from drifting.
const gateTest = `package gate

import (
	"runtime/debug"
	"strings"
	"testing"
)

func TestCheckPurego(t *testing.T) {
	const purego = "github.com/ebitengine/purego"
	deps := func(m ...*debug.Module) *debug.BuildInfo {
		return &debug.BuildInfo{Deps: append([]*debug.Module{{Path: "example.com/other", Version: "v9.9.9"}}, m...)}
	}
	tests := []struct {
		name string
		info *debug.BuildInfo
		ok   bool
		want string // substring of the error, or "" for none
	}{
		{"exact match", deps(&debug.Module{Path: purego, Version: "v0.11.1"}), true, ""},
		{"mismatch", deps(&debug.Module{Path: purego, Version: "v0.12.0"}), true, "linked github.com/ebitengine/purego v0.12.0"},
		{"replace with verified version", deps(&debug.Module{Path: purego, Version: "v0.12.0",
			Replace: &debug.Module{Path: "example.com/fork", Version: "v0.11.1"}}), true, ""},
		{"replace with unverified version", deps(&debug.Module{Path: purego, Version: "v0.11.1",
			Replace: &debug.Module{Path: "example.com/fork", Version: "v0.11.2-fork"}}), true, "linked github.com/ebitengine/purego v0.11.2-fork"},
		{"replace to local path", deps(&debug.Module{Path: purego, Version: "v0.12.0",
			Replace: &debug.Module{Path: "../purego"}}), true, ""},
		{"missing purego", deps(), true, ""},
		{"no build info", nil, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkPurego(tt.info, tt.ok)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("checkPurego = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkPurego = nil, want error containing %q", tt.want)
			}
			for _, s := range []string{tt.want, "verified only against v0.11.1", "ffi-eject -o internal/gate -pkg gate"} {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error %q does not contain %q", err, s)
				}
			}
		})
	}
}
`

func TestPuregoGateCheck(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/gate\n\ngo 1.23\n")
	writeFile(t, filepath.Join(dir, "purego_version_gate.go"),
		emitPuregoGate("gate", []string{"v0.11.1"}, "ffi-eject -o internal/gate -pkg gate"))
	writeFile(t, filepath.Join(dir, "gate_test.go"), gateTest)

	// The package is built for the host, and the gate is tagged to the
	// trampoline platforms; elsewhere there is nothing to test.
	cmd := exec.Command("go", "test", "-count=1", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "no test files") {
		t.Skipf("gate is not built on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
}

// TestPuregoGatePlanned checks that linkname mode emits the gate stamped with the
// resolved purego version, and inline mode, which has no purego dependency to
// check, does not.
func TestPuregoGatePlanned(t *testing.T) {
	repo := repoRoot(t)
	for _, tc := range []struct {
		mode, prefix string
		want         bool
	}{
		{"linkname", "", true},
		{"inline", "ejt_", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			o := options{
				src: repo, mod: repo, pkg: "ffi", mode: tc.mode, prefix: tc.prefix,
				puregoVersion: "v0.11.1", out: filepath.Join(t.TempDir(), "internal", "ffi"),
			}
			var plan []plannedFile
			var err error
			if tc.mode == "linkname" {
				plan, err = planLinkname(o)
			} else {
				plan, err = planInline(o)
			}
			if err != nil {
				t.Fatal(err)
			}
			var gate string
			for _, f := range plan {
				if f.name == "purego_version_gate.go" {
					gate = f.content
				}
			}
			if !tc.want {
				if gate != "" {
					t.Fatal("inline plan emits purego_version_gate.go")
				}
				return
			}
			for _, want := range []string{
				"package ffi",
				`var puregoVerified = []string{"v0.11.1"}`,
				`const puregoRegenerate = "ffi-eject -o `,
				"func init()",
			} {
				if !strings.Contains(gate, want) {
					t.Errorf("purego_version_gate.go missing %q\n%s", want, gate)
				}
			}
		})
	}
}

// TestPuregoGateRejectsDownstreamVersion is the case the gate exists for: a
// binary whose module graph selects a purego other than the one the copy was
// ejected against. It builds the same ejected package under both versions and
// runs it; only the verified one may start.
func TestPuregoGateRejectsDownstreamVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two binaries")
	}
	if runtime.GOOS == "windows" {
		t.Skip("gate is not built on windows/amd64")
	}
	repo := repoRoot(t)
	const verified, other = "v0.11.1", "v0.11.0"

	dir := t.TempDir()
	if err := run(options{
		src: repo, mod: repo, pkg: "ffi", mode: "linkname", puregoVersion: verified,
		out: filepath.Join(dir, "internal", "ffi"),
	}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "main.go"), `package main

import (
	"fmt"

	"example.com/gatee2e/internal/ffi"
)

func main() { fmt.Println("started", ffi.MaxArgs) }
`)

	for _, tc := range []struct {
		version string
		ok      bool
	}{
		{verified, true},
		{other, false},
	} {
		t.Run(tc.version, func(t *testing.T) {
			writeFile(t, filepath.Join(dir, "go.mod"),
				"module example.com/gatee2e\n\ngo 1.23\n\nrequire github.com/ebitengine/purego "+tc.version+"\n")
			os.Remove(filepath.Join(dir, "go.sum"))
			cmd := exec.Command("go", "run", "-mod=mod", ".")
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if tc.ok {
				if err != nil || !strings.Contains(string(out), "started") {
					t.Fatalf("purego %s: want a clean start, got %v\n%s", tc.version, err, out)
				}
				return
			}
			if err == nil {
				t.Fatalf("purego %s: binary started; the gate did not fire\n%s", tc.version, out)
			}
			for _, want := range []string{
				"panic: ffi: linked github.com/ebitengine/purego " + other,
				"verified only against " + verified,
				"ffi-eject -o ",
			} {
				if !strings.Contains(string(out), want) {
					t.Errorf("purego %s: output missing %q\n%s", tc.version, want, out)
				}
			}
		})
	}
}
