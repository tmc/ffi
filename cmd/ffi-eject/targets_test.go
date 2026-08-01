package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestTargetPrunes checks that a narrowed eject drops the files no selected
// platform builds and keeps the ones it does — and that the result still builds.
//
// The expectations here are deliberately concrete rather than derived: the point
// of routing the decision through go list is that this test and the tool read the
// build constraints by different means, so a wrong tag shows up as a disagreement.
func TestTargetPrunes(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects and builds a module")
	}
	mod := newPatchModule(t)

	o := patchOptions(t, mod, "")
	o.targets = "darwin/arm64"
	if err := run(o); err != nil {
		t.Fatalf("eject: %v", err)
	}

	got := dirEntries(t, o.out)
	for _, want := range []string{
		"vendor_sys_arm64.s",     // the selected architecture
		"vendor_dlfcn_darwin.go", // the selected GOOS
		"vendor_loader_unix.go",
		"dispatch_inline.go",
		"ffi.go",
	} {
		if !got[want] {
			t.Errorf("darwin/arm64 eject is missing %s", want)
		}
	}
	for _, unwanted := range []string{
		"vendor_sys_amd64.s",    // other architecture
		"vendor_abi_amd64.h",    // and the header only it includes
		"vendor_dlfcn_linux.go", // other GOOS
		"vendor_dlfcn_freebsd.go",
		"vendor_dlfcn_netbsd.go",
		"open_windows.go",
		"call_windows_amd64.go",
	} {
		if got[unwanted] {
			t.Errorf("darwin/arm64 eject still carries %s", unwanted)
		}
	}

	build := exec.Command("go", "build", "-mod=mod", "./internal/ffi")
	build.Dir = mod
	build.Env = append(os.Environ(), "GOOS=darwin", "GOARCH=arm64", "CGO_ENABLED=1")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("narrowed eject does not build: %v\n%s", err, out)
	}
}

// TestTargetWindowsPrunesUnix checks the other direction: a Windows-only eject
// keeps none of the dlfcn loader, which Windows reaches libraries without.
func TestTargetWindowsPrunesUnix(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	mod := newPatchModule(t)

	o := patchOptions(t, mod, "")
	o.targets = "windows/arm64"
	o.withConformance = false
	if err := run(o); err != nil {
		t.Fatalf("eject: %v", err)
	}

	got := dirEntries(t, o.out)
	if !got["open_windows.go"] {
		t.Error("windows eject is missing open_windows.go")
	}
	for _, unwanted := range []string{
		"vendor_dlfcn_stubs.s",
		"vendor_dlfcn_darwin.go",
		"vendor_loader_unix.go",
		"vendor_sys_amd64.s",
	} {
		if got[unwanted] {
			t.Errorf("windows/arm64 eject still carries %s", unwanted)
		}
	}
}

// TestTargetPrunedPatch fails an eject whose patch modified a file that -target
// then dropped. The patch would otherwise be applied and discarded in silence,
// which reads exactly like a change that shipped.
func TestTargetPrunedPatch(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	mod := newPatchModule(t)
	amd64Patch := strings.ReplaceAll(markerPatch, "arm64", "amd64")
	patchDir := writePatchDir(t, map[string]string{"sys_amd64.s.patch": amd64Patch})

	o := patchOptions(t, mod, patchDir)
	o.targets = "darwin/arm64"
	err := run(o)
	if err == nil {
		t.Fatal("expected an error when -target drops a patched file")
	}
	if !strings.Contains(err.Error(), "sys_amd64.s.patch") {
		t.Errorf("error does not name the dropped patch: %v", err)
	}
}

func TestParseTargets(t *testing.T) {
	tests := []struct {
		name    string
		spec    string
		wantErr bool
		want    []string
	}{
		{name: "empty is everything", spec: "", want: nil},
		{name: "single", spec: "darwin/arm64", want: []string{"darwin/arm64"}},
		{
			// GOOS and GOARCH are selected independently, so two pairs also select
			// their cross terms; the doc comment on list says why.
			name: "two pairs pull in cross terms",
			spec: "darwin/arm64,linux/amd64",
			want: []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64"},
		},
		{name: "spaces tolerated", spec: " darwin/arm64 , linux/arm64 ", want: []string{"darwin/arm64", "linux/arm64"}},
		{name: "missing slash", spec: "darwin", wantErr: true},
		{name: "unknown goos", spec: "plan9/arm64", wantErr: true},
		{name: "unsupported goarch", spec: "darwin/riscv64", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts, err := parseTargets(tt.spec)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseTargets(%q) succeeded, want an error", tt.spec)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseTargets(%q): %v", tt.spec, err)
			}
			if tt.spec == "" {
				if !ts.isAll() {
					t.Error("an empty -target should select every supported platform")
				}
				return
			}
			if got := strings.Join(ts.list(), ","); got != strings.Join(tt.want, ",") {
				t.Errorf("targets = %s, want %s", got, strings.Join(tt.want, ","))
			}
		})
	}
}

func TestTargetRejectedInLinknameMode(t *testing.T) {
	o := options{out: "out", mode: "linkname", targets: "darwin/arm64"}
	if err := o.validate(); err == nil {
		t.Fatal("expected -target to be rejected in linkname mode")
	}
}

func dirEntries(t *testing.T, dir string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	got := make(map[string]bool)
	for _, e := range entries {
		got[filepath.Base(e.Name())] = true
	}
	return got
}
