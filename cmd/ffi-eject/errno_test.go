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
// settings. Whether the trampoline really returns errno is TestCall_Errno's job,
// in the ejected suite, on a linux machine.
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
		got := readFile(t, filepath.Join(o.out, name))
		if !strings.Contains(got, "·errnoLocation(SB)") {
			t.Errorf("%s does not call through errnoLocation; the errno patch did not apply", name)
		}
		if !strings.Contains(got, "Patched with -with-errno") {
			t.Errorf("%s does not record that it was patched:\n%s", name, firstLines(got, 3))
		}
	}
	if got := readFile(t, filepath.Join(o.out, "vendor_errno_linux.go")); !strings.Contains(got, "var errnoLocation uintptr") {
		t.Errorf("vendor_errno_linux.go does not declare errnoLocation:\n%s", got)
	}
	if got := readFile(t, filepath.Join(o.out, "conformance_"+errnoCaptureFile)); !strings.Contains(got, "linuxErrno = true") {
		t.Errorf("conformance suite does not expect errno on linux:\n%s", got)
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

// TestErrnoComposesWithPatch checks that -with-errno and a -patch for the same file
// both land, and that the file names both.
func TestErrnoComposesWithPatch(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	mod := newPatchModule(t)
	o := patchOptions(t, mod, writePatchDir(t, map[string]string{"sys_arm64.s.patch": markerPatch}))
	o.withErrno = true
	if err := run(o); err != nil {
		t.Fatalf("eject: %v", err)
	}
	got := readFile(t, filepath.Join(o.out, "vendor_sys_arm64.s"))
	for _, want := range []string{"// ffi-eject test patch marker", "·errnoLocation(SB)", "Patched with -with-errno and sys_arm64.s.patch"} {
		if !strings.Contains(got, want) {
			t.Errorf("vendor_sys_arm64.s is missing %q", want)
		}
	}
}

// TestErrnoPatchOverlap checks that a -patch hunk whose context the errno change
// rewrites fails, and says why: the patch is written against pristine upstream
// and applies cleanly without -with-errno, so an error naming only the patch
// would send its author looking in the wrong place.
func TestErrnoPatchOverlap(t *testing.T) {
	if testing.Short() {
		t.Skip("ejects a module")
	}
	const overlap = `--- a/sys_arm64.s
+++ b/sys_arm64.s
@@ -129,4 +129,4 @@
 	MOVD R0, syscallArgs_a3(R2) // save errno
 #else
-	MOVD $0, syscallArgs_a3(R2) // no errno here: clear the input argument
+	MOVD $0, syscallArgs_a3(R2) // cleared
 #endif
`
	mod := newPatchModule(t)
	o := patchOptions(t, mod, writePatchDir(t, map[string]string{"sys_arm64.s.patch": overlap}))
	if err := run(o); err != nil {
		t.Fatalf("overlap patch does not apply to pristine upstream, so this test proves nothing: %v", err)
	}

	o.withErrno = true
	err := run(o)
	if err == nil {
		t.Fatal("expected an error for a patch that overlaps -with-errno")
	}
	if !strings.Contains(err.Error(), "-with-errno") {
		t.Errorf("error does not name -with-errno: %v", err)
	}
}
