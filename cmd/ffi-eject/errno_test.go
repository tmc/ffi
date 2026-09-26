package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestErrnoEject checks the shape of a -with-errno eject and that it type-checks,
// conformance suite included, for both linux architectures under both cgo
// settings. Whether CallErrno really returns errno is TestCallErrno's job, in the
// ejected suite, on a linux machine.
func TestErrnoEject(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects and cross-vets a module")
	}
	mod := newPatchModule(t)
	o := patchOptions(t, mod, "")
	o.withErrno = true
	o.withFakecgo = true
	o.withConformance = true
	if err := run(o); err != nil {
		t.Fatalf("eject: %v", err)
	}

	for _, name := range []string{"vendor_sys_amd64.s", "vendor_sys_arm64.s"} {
		if got := readFile(t, filepath.Join(o.out, name)); strings.Contains(got, "errnoLocation") {
			t.Errorf("%s reads errno; -with-errno must leave the stock trampoline alone", name)
		}
	}
	for _, arch := range []string{"amd64", "arm64"} {
		name := "vendor_errno_linux_" + arch + ".s"
		got := readFile(t, filepath.Join(o.out, name))
		for _, want := range []string{"TEXT " + o.prefix + "syscallXErrno(SB)", o.prefix + "syscallX(SB)", "·errnoLocation(SB)"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s is missing %q", name, want)
			}
		}
	}
	if got := readFile(t, filepath.Join(o.out, "call_errno.go")); !strings.Contains(got, "func CallErrno(") {
		t.Errorf("call_errno.go does not define CallErrno:\n%s", got)
	}
	if got := readFile(t, filepath.Join(o.out, "conformance_callerrno_test.go")); !strings.Contains(got, "func TestCallErrno(") {
		t.Errorf("conformance suite does not test CallErrno:\n%s", got)
	}
	if got := readFile(t, filepath.Join(o.out, "ffi.go")); !strings.Contains(got, " -with-errno") {
		t.Errorf("regenerate line omits -with-errno:\n%s", firstLines(got, 8))
	}

	verify := o
	verify.verify = true
	if err := run(verify); err != nil {
		t.Errorf("-verify on a fresh -with-errno eject: %v", err)
	}

	for _, goarch := range []string{"amd64", "arm64"} {
		for _, cgo := range []string{"0", "1"} {
			t.Run("linux_"+goarch+"_cgo"+cgo, func(t *testing.T) {
				env := []string{"GOOS=linux", "GOARCH=" + goarch, "CGO_ENABLED=" + cgo, "GOWORK=off"}
				if cgo == "1" {
					cc, ok := linuxCC(goarch)
					if !ok {
						t.Skipf("no C compiler for linux/%s; runtime/cgo cannot build", goarch)
					}
					if cc != "" {
						env = append(env, "CC="+cc)
					}
				}
				cmd := exec.Command("go", "vet", "-mod=mod", "./internal/ffi")
				cmd.Dir = mod
				cmd.Env = append(os.Environ(), env...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("go vet: %v\n%s", err, out)
				}
			})
		}
	}
}

// linuxCC returns a CC value that builds C for linux/goarch, "" meaning the
// default one, and reports whether there is one. The native compiler serves on a
// linux host of the same architecture; elsewhere zig, if installed, cross-compiles.
func linuxCC(goarch string) (string, bool) {
	if runtime.GOOS == "linux" && runtime.GOARCH == goarch {
		return "", true
	}
	if _, err := exec.LookPath("zig"); err != nil {
		return "", false
	}
	target := map[string]string{"amd64": "x86_64-linux-gnu", "arm64": "aarch64-linux-gnu"}[goarch]
	return "zig cc -target " + target, true
}
