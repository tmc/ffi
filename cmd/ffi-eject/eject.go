package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// bridgeFiles are the tmc/ffi source files that constitute the zero-alloc bridge
// in linkname mode. They are copied verbatim except for a package-name rewrite.
// dispatch_purego.go and open_unix.go are the seam files; in inline mode they are
// replaced (see the inline plan, not yet implemented).
var bridgeFiles = []string{
	"ffi.go",
	"call_funnel.go",
	"dispatch_purego.go",
	"stub.s",
	"open_unix.go",
	"open_windows.go",
	"call_windows_amd64.go",
}

// registerFiles are the reflection tier, ejected only with -with-register. They
// keep a real purego import, so they are incompatible with a zero-dep goal.
var registerFiles = []string{"register.go"}

// plannedFile is one file ffi-eject will write into the consumer's package.
type plannedFile struct {
	name    string // basename in the output dir
	origin  string // "copy:<src>", "emit:go.mod", "emit:abi-guard", "gen:ffi-callgen"
	content string // resolved content, or "" when stubbed
}

var packageLineRE = regexp.MustCompile(`(?m)^package ffi$`)

// run resolves the plan for the requested mode and either prints it (dry-run) or
// writes it.
func run(o options) error {
	if o.pkg == "" {
		o.pkg = filepath.Base(o.out)
	}

	var plan []plannedFile
	var err error
	switch o.mode {
	case "linkname":
		plan, err = planLinkname(o)
	case "inline":
		return fmt.Errorf("-mode=inline is not yet implemented (design step 4); use -mode=linkname")
	}
	if err != nil {
		return err
	}

	if o.dryRun {
		printPlan(o, plan)
		return nil
	}
	return writePlan(o, plan)
}

// planLinkname builds the file plan for the default linkname mode: copy the
// bridge, emit a version-pinned go.mod fragment, and emit the ABI-guard test into
// the consumer's tree (design R1/C3 — the guard fails loudly in the consumer's CI
// if a purego bump drifts the syscallArgs layout the linkname depends on).
func planLinkname(o options) ([]plannedFile, error) {
	files := bridgeFiles
	if o.withRegister {
		files = append(append([]string{}, files...), registerFiles...)
	}

	src, err := resolveFFISource(o)
	if err != nil {
		return nil, err
	}
	var plan []plannedFile
	for _, f := range files {
		content, err := copyBridgeFile(src, f, o.pkg)
		if err != nil {
			return nil, err
		}
		plan = append(plan, plannedFile{
			name:    f,
			origin:  "copy:" + filepath.Join(src, f),
			content: content,
		})
	}

	ver, err := resolvePuregoVersion(o)
	if err != nil {
		return nil, err
	}
	plan = append(plan,
		plannedFile{name: "go.mod.fragment", origin: "emit:go.mod", content: emitGoModFragment(ver)},
		plannedFile{name: "abi_guard_ejected_test.go", origin: "emit:abi-guard", content: emitABIGuard(o.pkg, ver)},
	)

	if o.withWrappers {
		content, err := generateWrappers(src, o)
		if err != nil {
			return nil, err
		}
		plan = append(plan, plannedFile{name: "calls.go", origin: "gen:ffi-callgen", content: content})
	}
	return plan, nil
}

func resolveFFISource(o options) (string, error) {
	if o.src != "" {
		return cleanDir(o.src)
	}
	dir, err := goListModuleDir(o.mod, "github.com/tmc/ffi")
	if err != nil {
		return "", fmt.Errorf("resolve tmc/ffi source from -mod: %w", err)
	}
	return cleanDir(dir)
}

func cleanDir(dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	return filepath.Clean(dir), nil
}

func copyBridgeFile(src, name, pkg string) (string, error) {
	path := filepath.Join(src, name)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if filepath.Ext(name) != ".go" {
		return string(data), nil
	}
	if !packageLineRE.Match(data) {
		return "", fmt.Errorf("%s: missing package ffi declaration", path)
	}
	return string(packageLineRE.ReplaceAll(data, []byte("package "+pkg))), nil
}

func resolvePuregoVersion(o options) (string, error) {
	if o.puregoVersion != "" {
		return o.puregoVersion, nil
	}
	version, err := goListModuleVersion(o.mod, "github.com/ebitengine/purego")
	if err != nil {
		return "", fmt.Errorf("resolve purego version from -mod: %w", err)
	}
	if version == "" {
		return "", fmt.Errorf("github.com/ebitengine/purego has no module version; pass -purego-version")
	}
	return version, nil
}

func goListModuleDir(modDir, module string) (string, error) {
	return goListModuleField(modDir, module, "{{.Dir}}")
}

func goListModuleVersion(modDir, module string) (string, error) {
	return goListModuleField(modDir, module, "{{.Version}}")
}

func goListModuleField(modDir, module, format string) (string, error) {
	cmd := exec.Command("go", "list", "-m", "-f", format, module)
	cmd.Dir = modDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("go list -m %s: %w\n%s", module, err, bytes.TrimSpace(out))
	}
	return strings.TrimSpace(string(out)), nil
}

func generateWrappers(src string, o options) (string, error) {
	outDir, err := os.MkdirTemp("", "ffi-eject-callgen-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(outDir)

	out := filepath.Join(outDir, "calls.go")
	args := []string{"run", ".", "-o", out, "-pkg", o.pkg, "-ffi-import", ""}
	if o.callgenConfig != "" {
		configPath, err := filepath.Abs(o.callgenConfig)
		if err != nil {
			return "", err
		}
		args = append(args, "-config", configPath)
	}
	cmd := exec.Command("go", args...)
	cmd.Dir = filepath.Join(src, "cmd", "ffi-callgen")
	if outBytes, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("run ffi-callgen: %w\n%s", err, bytes.TrimSpace(outBytes))
	}
	data, err := os.ReadFile(out)
	if err != nil {
		return "", fmt.Errorf("read generated wrappers: %w", err)
	}
	return string(data), nil
}

// emitGoModFragment returns the require line the consumer must have so the
// linkname target resolves. The version is pinned EXACTLY (not a range): the
// //go:linkname to purego.syscallXABI0 has no semver contract, so an unvetted
// bump could silently drift the ABI (design R1).
func emitGoModFragment(puregoVersion string) string {
	return fmt.Sprintf(
		"// ffi-eject linkname mode requires stock purego, pinned exactly.\n"+
			"// A bump must be accompanied by re-running the ejected ABI-guard test.\n"+
			"require github.com/ebitengine/purego %s\n", puregoVersion)
}

// emitABIGuard returns the ABI-guard test written into the consumer's package. It
// asserts the ejected syscallArgs layout still matches what the linkname'd
// trampoline expects; it must FAIL loudly in the consumer's CI on a drifted
// purego. The body is a template stub here; step-2 wiring fills the concrete
// Sizeof/offset assertions ported from ffi's abi_layout_test.go.
func emitABIGuard(pkg, puregoVersion string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// Code generated by ffi-eject; DO NOT EDIT.\n")
	fmt.Fprintf(&b, "// ABI-guard for the ejected bridge: fails if purego %s drifts the\n", puregoVersion)
	fmt.Fprintf(&b, "// syscallArgs layout the //go:linkname trampoline depends on.\n\n")
	fmt.Fprintf(&b, "//go:build ((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || (windows && arm64)\n\n")
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	fmt.Fprintf(&b, "import (\n")
	fmt.Fprintf(&b, "\t\"os\"\n")
	fmt.Fprintf(&b, "\t\"os/exec\"\n")
	fmt.Fprintf(&b, "\t\"path/filepath\"\n")
	fmt.Fprintf(&b, "\t\"runtime\"\n")
	fmt.Fprintf(&b, "\t\"testing\"\n")
	fmt.Fprintf(&b, "\t\"unsafe\"\n")
	fmt.Fprintf(&b, ")\n\n")
	fmt.Fprintf(&b, "func TestEjectedABILayout(t *testing.T) {\n")
	fmt.Fprintf(&b, "\tconst word = unsafe.Sizeof(uintptr(0))\n")
	fmt.Fprintf(&b, "\tconst wantWords = 1 + 32 + 8 + 1\n")
	fmt.Fprintf(&b, "\tif got := unsafe.Sizeof(syscallArgs{}); got != wantWords*word {\n")
	fmt.Fprintf(&b, "\t\tt.Fatalf(\"syscallArgs size = %%d bytes, want %%d; purego layout changed\", got, wantWords*int(word))\n")
	fmt.Fprintf(&b, "\t}\n")
	fmt.Fprintf(&b, "\tvar s syscallArgs\n")
	fmt.Fprintf(&b, "\tfor _, c := range []struct { name string; off, want uintptr }{\n")
	fmt.Fprintf(&b, "\t\t{\"a1\", unsafe.Offsetof(s.a1), 1},\n")
	fmt.Fprintf(&b, "\t\t{\"f1\", unsafe.Offsetof(s.f1), 33},\n")
	fmt.Fprintf(&b, "\t\t{\"arm64_r8\", unsafe.Offsetof(s.arm64_r8), 41},\n")
	fmt.Fprintf(&b, "\t} {\n")
	fmt.Fprintf(&b, "\t\tif got := c.off / word; got != c.want {\n")
	fmt.Fprintf(&b, "\t\t\tt.Errorf(\"Offsetof(%%s) = word %%d, want %%d; purego reordered fields\", c.name, got, c.want)\n")
	fmt.Fprintf(&b, "\t\t}\n")
	fmt.Fprintf(&b, "\t}\n")
	fmt.Fprintf(&b, "}\n\n")
	fmt.Fprintf(&b, "func TestEjectedTrampolinePopulated(t *testing.T) {\n")
	fmt.Fprintf(&b, "\tif syscallXABI0 == 0 {\n")
	fmt.Fprintf(&b, "\t\tt.Fatal(\"syscallXABI0 == 0: purego trampoline address not populated\")\n")
	fmt.Fprintf(&b, "\t}\n")
	fmt.Fprintf(&b, "}\n\n")
	fmt.Fprintf(&b, "func TestEjectedABIReuse(t *testing.T) {\n")
	fmt.Fprintf(&b, "\tif runtime.GOOS == \"windows\" {\n")
	fmt.Fprintf(&b, "\t\tt.Skip(\"cc shared-library fixture is not portable to windows\")\n")
	fmt.Fprintf(&b, "\t}\n")
	fmt.Fprintf(&b, "\tfn := buildEjectedSym(t, srcEjectedSum15, \"sum15\")\n")
	fmt.Fprintf(&b, "\tfor i := 0; i < 2; i++ {\n")
	fmt.Fprintf(&b, "\t\tvar args [MaxArgs]uintptr\n")
	fmt.Fprintf(&b, "\t\tfor k := 0; k < 15; k++ { args[k] = uintptr(k + 1) }\n")
	fmt.Fprintf(&b, "\t\tr1, _, _ := Call(fn, 15, &args, 0)\n")
	fmt.Fprintf(&b, "\t\tif int64(r1) != 120 {\n")
	fmt.Fprintf(&b, "\t\t\tt.Fatalf(\"iter %%d: sum15 = %%d, want 120\", i, int64(r1))\n")
	fmt.Fprintf(&b, "\t\t}\n")
	fmt.Fprintf(&b, "\t}\n")
	fmt.Fprintf(&b, "}\n\n")
	fmt.Fprintf(&b, "const srcEjectedSum15 = `\n")
	fmt.Fprintf(&b, "#include <stdint.h>\n")
	fmt.Fprintf(&b, "int64_t sum15(int64_t a1,int64_t a2,int64_t a3,int64_t a4,int64_t a5,\n")
	fmt.Fprintf(&b, "              int64_t a6,int64_t a7,int64_t a8,int64_t a9,int64_t a10,\n")
	fmt.Fprintf(&b, "              int64_t a11,int64_t a12,int64_t a13,int64_t a14,int64_t a15){\n")
	fmt.Fprintf(&b, "    return a1+a2+a3+a4+a5+a6+a7+a8+a9+a10+a11+a12+a13+a14+a15;\n")
	fmt.Fprintf(&b, "}`\n\n")
	fmt.Fprintf(&b, "func buildEjectedSym(tb testing.TB, code, sym string) uintptr {\n")
	fmt.Fprintf(&b, "\ttb.Helper()\n")
	fmt.Fprintf(&b, "\tdir := tb.TempDir()\n")
	fmt.Fprintf(&b, "\tsrc := filepath.Join(dir, \"g.c\")\n")
	fmt.Fprintf(&b, "\tif err := os.WriteFile(src, []byte(code), 0o644); err != nil { tb.Fatal(err) }\n")
	fmt.Fprintf(&b, "\text := \".so\"\n")
	fmt.Fprintf(&b, "\tif runtime.GOOS == \"darwin\" { ext = \".dylib\" }\n")
	fmt.Fprintf(&b, "\tlib := filepath.Join(dir, \"libg\"+ext)\n")
	fmt.Fprintf(&b, "\tcc := os.Getenv(\"CC\")\n")
	fmt.Fprintf(&b, "\tif cc == \"\" { cc = \"cc\" }\n")
	fmt.Fprintf(&b, "\tif out, err := exec.Command(cc, \"-shared\", \"-fPIC\", \"-o\", lib, src).CombinedOutput(); err != nil {\n")
	fmt.Fprintf(&b, "\t\ttb.Fatalf(\"cc: %%v\\n%%s\", err, out)\n")
	fmt.Fprintf(&b, "\t}\n")
	fmt.Fprintf(&b, "\th, err := Open(lib)\n")
	fmt.Fprintf(&b, "\tif err != nil { tb.Fatal(err) }\n")
	fmt.Fprintf(&b, "\tfn, err := Sym(h, sym)\n")
	fmt.Fprintf(&b, "\tif err != nil { tb.Fatal(err) }\n")
	fmt.Fprintf(&b, "\treturn fn\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}
