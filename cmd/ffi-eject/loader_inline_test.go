package main

import (
	"fmt"
	"go/build"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A successful package build does not prove the dlopen address denotes code.
// Exercise the emitted loader in a child process, both with runtime/cgo and
// with fakecgo, and beside stock purego when using runtime/cgo.
func TestInlineLoader(t *testing.T) {
	if (runtime.GOOS != "darwin" && runtime.GOOS != "linux") || (runtime.GOARCH != "arm64" && runtime.GOARCH != "amd64") {
		t.Skip("native Unix loader fixture")
	}
	dir := t.TempDir()
	cfile := filepath.Join(dir, "fixture.c")
	writeFile(t, cfile, "int fixture_answer(void) { return 73; }\n")
	lib := filepath.Join(dir, "fixture.so")
	cc := os.Getenv("CC")
	if cc == "" {
		cc = "cc"
	}
	args := []string{"-shared", "-fPIC", "-o", lib, cfile}
	if runtime.GOOS == "darwin" {
		arch := runtime.GOARCH
		if arch == "amd64" {
			arch = "x86_64"
		}
		args = append([]string{"-arch", arch}, args...)
	}
	if out, err := exec.Command(cc, args...).CombinedOutput(); err != nil {
		t.Fatalf("C fixture: %v\n%s", err, out)
	}
	for _, tc := range []struct {
		name, cgo string
		stock     bool
	}{
		{"cgo", "1", false}, {"fakecgo", "0", false}, {"coexist", "1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mod := newPatchModule(t)
			o := patchOptions(t, mod, "")
			o.targets = runtime.GOOS + "/" + runtime.GOARCH
			o.withFakecgo = tc.cgo == "0"
			if err := run(o); err != nil {
				t.Fatal(err)
			}
			imports, stock := "", ""
			if tc.stock {
				imports = `"github.com/ebitengine/purego"`
				stock = `h,err:=purego.Dlopen(os.Args[1],purego.RTLD_NOW);if err!=nil {panic(err)};if err:=purego.Dlclose(h);err!=nil {panic(err)}`
			}
			writeFile(t, filepath.Join(mod, "main.go"), fmt.Sprintf(`package main
import("fmt";"os";ffi "example.com/patched/internal/ffi";%s)
func main() {
 %s
 if _,err:=ffi.Open(os.Args[1]+".missing");err==nil {panic("missing library accepted")}
 for i:=0;i<2;i++ {
  h,err:=ffi.Open(os.Args[1]);if err!=nil {panic(err)}
  if _,err:=ffi.Sym(h,"missing_fixture_symbol");err==nil {panic("missing symbol accepted")}
  fn,err:=ffi.Sym(h,"fixture_answer");if err!=nil {panic(err)}
  var args [ffi.MaxArgs]uintptr
  got,_,_:=ffi.Call(fn,0,&args,0);if got!=73 {panic(fmt.Sprintf("answer = %%d",got))}
  if err:=ffi.Close(h);err!=nil {panic(err)}
 }
 fmt.Println("inline loader passed")
}
`, imports, stock))
			cmd := exec.Command("go", "run", "-mod=mod", ".", lib)
			cmd.Dir = mod
			cmd.Env = append(os.Environ(), "CGO_ENABLED="+tc.cgo, "GOWORK=off")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("loader subprocess: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "inline loader passed") {
				t.Fatalf("missing receipt: %s", out)
			}
		})
	}
}

// Check ELF selection even when the native end-to-end test runs on Darwin.
func TestInlineLoaderStubsBuild(t *testing.T) {
	mod := newPatchModule(t)
	o := patchOptions(t, mod, "")
	if err := run(o); err != nil {
		t.Fatal(err)
	}
	stubs := readFile(t, filepath.Join(o.out, "vendor_dlfcn_stubs.s"))
	for i, line := range strings.Split(stubs, "\n") {
		if strings.TrimRight(line, " \t") != line {
			t.Errorf("vendor_dlfcn_stubs.s:%d: trailing whitespace", i+1)
		}
	}
	for _, goos := range []string{"darwin", "linux", "freebsd", "netbsd"} {
		for _, goarch := range []string{"amd64", "arm64"} {
			for _, cgo := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/cgo=%t", goos, goarch, cgo), func(t *testing.T) {
					ctx := build.Default
					ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = goos, goarch, cgo
					for _, name := range []string{"vendor_loader_unix.go", "vendor_dlfcn_stubs.s"} {
						match, err := ctx.MatchFile(o.out, name)
						if err != nil {
							t.Fatal(err)
						}
						if !match {
							t.Errorf("%s excluded from loader build", name)
						}
					}
				})
			}
		}
	}
}
