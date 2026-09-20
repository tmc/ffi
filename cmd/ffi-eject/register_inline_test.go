package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInlineRegisterConformance(t *testing.T) {
	if runtime.GOARCH != "arm64" || (runtime.GOOS != "darwin" && runtime.GOOS != "linux") {
		t.Skip("ARM64 register ABI")
	}
	mod := newPatchModule(t)
	o := patchOptions(t, mod, "")
	o.withRegister = true
	o.withConformance = true
	if err := o.validate(); err != nil {
		t.Fatal(err)
	}
	if err := run(o); err != nil {
		t.Fatal(err)
	}
	assertInlineZeroDep(t, o.out)
	o.verify = true
	if err := run(o); err != nil {
		t.Fatal(err)
	}
	runTests := func() ([]byte, error) {
		cmd := exec.Command("go", "test", "-mod=mod", "-count=1", "-run", "TestRegisterFunc|ExampleRegisterFunc", "-v", "./...")
		cmd.Dir = mod
		cmd.Env = append(os.Environ(), "CGO_ENABLED=1")
		return cmd.CombinedOutput()
	}
	if out, err := runTests(); err != nil {
		t.Fatalf("inline register: %v\n%s", err, out)
	}
	// A discarded final word must fail both the byte-drift gate and the live
	// argument test. This reproduces the measured 12-byte truncation mechanism.
	name := filepath.Join(o.out, "register_func.go")
	src := readFile(t, name)
	needle := "copy(args[n:n+count], words[:count])"
	if !strings.Contains(src, needle) {
		t.Fatal("mutation site missing")
	}
	writeFile(t, name, strings.Replace(src, needle, "copy(args[n:n+count], words[:count]); if v.Type().Size() == 12 { args[n+1] = 0 }", 1))
	if err := run(o); err == nil {
		t.Fatal("verify accepted modified marshaler")
	}
	out, err := runTests()
	if err == nil || !strings.Contains(string(out), "FAIL: TestRegisterFuncStruct/argument12") {
		t.Fatalf("truncation mutant escaped assertion: %v\n%s", err, out)
	}
}
