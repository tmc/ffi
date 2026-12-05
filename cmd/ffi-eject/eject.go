package main

import (
	"bytes"
	"fmt"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/tmc/ffi/internal/vendorcore"
)

const puregoPath = "github.com/ebitengine/purego"

// linknameBridgeFiles are the tmc/ffi source files that constitute the
// zero-alloc bridge in linkname mode. They are copied verbatim except for a
// package-name rewrite.
var linknameBridgeFiles = []string{
	"ffi.go",
	"call_funnel.go",
	"dispatch_purego.go",
	"stub.s",
	"call_windows_amd64.go",
}

// loaderFiles are the Open/Sym/Close dynamic-loading tier, ejected in linkname
// mode only with -with-loader. Consumers that resolve symbols with
// purego.Dlopen/Dlsym directly — the common case — never call these, so they are
// opt-in rather than dead weight in every ejected copy. Inline mode does not
// consult this list: its zero-dep goal requires the loader it emits itself.
// loader.go and its platform halves are part of this tier and not of the core: they
// are the typed layer (Load, Library, the LoadOptions) over the same three calls.
// The per-GOOS loader_nodelete_*.go files carry the one dlopen constant purego does
// not export, so all of them ship together or none do.
var loaderFiles = []string{
	"open_unix.go",
	"open_windows.go",
	"loader.go",
	"loader_unix.go",
	"loader_windows.go",
	"loader_nodelete_darwin.go",
	"loader_nodelete_linux.go",
	"loader_nodelete_freebsd.go",
	"loader_nodelete_netbsd.go",
	"loader_noexec.go",
	"loader_noexec_linux.go",
	"loader_noexec_other.go",
}

// inlineBridgeFiles are the common bridge files for inline mode. The purego seam
// files are replaced by generated local-trampoline and loader files.
var inlineBridgeFiles = []string{
	"ffi.go",
	"call_funnel.go",
	"stub.s",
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
		plan, err = planInline(o)
	}
	if err != nil {
		return err
	}
	if err := formatPlan(plan); err != nil {
		return err
	}

	if o.dryRun {
		printPlan(o, plan)
		return nil
	}
	if o.verify {
		return verifyPlan(o, plan)
	}
	return writePlan(o, plan)
}

// formatPlan gofmts every Go file in the plan. The emitted files come from
// templates as well as copies, and consumers cannot reformat them without
// breaking -verify, so the output has to be gofmt-clean as written.
func formatPlan(plan []plannedFile) error {
	for i, f := range plan {
		if !strings.HasSuffix(f.name, ".go") || f.content == "" {
			continue
		}
		src, err := format.Source([]byte(f.content))
		if err != nil {
			return fmt.Errorf("format %s: %w", f.name, err)
		}
		plan[i].content = string(src)
	}
	return nil
}

// planLinkname builds the file plan for the default linkname mode: copy the
// bridge, emit a version-pinned go.mod fragment, and emit the ABI-guard test into
// the consumer's tree (design R1/C3 — the guard fails loudly in the consumer's CI
// if a purego bump drifts the syscallArgs layout the linkname depends on). The
// guard runs only in the consumer's own module graph, so the plan also carries
// purego_version_gate.go, which checks the purego a binary actually links.
func planLinkname(o options) ([]plannedFile, error) {
	files := append([]string{}, linknameBridgeFiles...)
	if o.withLoader {
		files = append(files, loaderFiles...)
	}
	if o.withRegister {
		files = append(files, registerFiles...)
	}

	src, err := resolveFFISource(o)
	if err != nil {
		return nil, err
	}
	ver, err := resolvePuregoVersion(o)
	if err != nil {
		return nil, err
	}
	banner := stamp(o, resolveFFIVersion(o), ver)

	var plan []plannedFile
	for _, f := range files {
		content, err := copyBridgeFile(src, f, o.pkg, banner)
		if err != nil {
			return nil, err
		}
		plan = append(plan, plannedFile{
			name:    f,
			origin:  "copy:" + filepath.Join(src, f),
			content: content,
		})
	}

	plan = append(plan,
		plannedFile{name: "go.mod.fragment", origin: "emit:go.mod", content: emitGoModFragment(ver)},
		plannedFile{name: "abi_guard_ejected_test.go", origin: "emit:abi-guard", content: emitABIGuard(o.pkg, ver)},
		plannedFile{name: "abi_guard_ejected_unix_test.go", origin: "emit:abi-guard-unix", content: emitABIGuardUnix(o.pkg)},
		plannedFile{name: "fakecgo_assert.go", origin: "emit:fakecgo-assert", content: emitFakecgoAssert(o.pkg)},
		plannedFile{name: "purego_version_gate.go", origin: "emit:purego-gate", content: emitPuregoGate(o.pkg, []string{ver}, regenCommand(o))},
	)

	if o.withWrappers {
		content, err := generateWrappers(src, o)
		if err != nil {
			return nil, err
		}
		plan = append(plan, plannedFile{name: "calls.go", origin: "gen:ffi-callgen", content: content})
	}
	if o.withConformance {
		conf, err := planConformance(o, src)
		if err != nil {
			return nil, err
		}
		plan = append(plan, conf...)
	}
	return plan, nil
}

func planInline(o options) ([]plannedFile, error) {
	src, err := resolveFFISource(o)
	if err != nil {
		return nil, err
	}
	puregoSrc, puregoVersion, err := resolvePurego(o)
	if err != nil {
		return nil, err
	}

	targets, err := parseTargets(o.targets)
	if err != nil {
		return nil, err
	}

	banner := stamp(o, resolveFFIVersion(o), puregoVersion)

	var plan []plannedFile
	for _, f := range inlineBridgeFiles {
		content, err := copyBridgeFile(src, f, o.pkg, banner)
		if err != nil {
			return nil, err
		}
		plan = append(plan, plannedFile{
			name:    f,
			origin:  "copy:" + filepath.Join(src, f),
			content: content,
		})
	}

	if o.withRegister {
		content, err := copyBridgeFile(src, "register_func.go", o.pkg, banner)
		if err != nil {
			return nil, err
		}
		plan = append(plan, plannedFile{name: "register_func.go", origin: "copy:" + filepath.Join(src, "register_func.go"), content: content})
	}

	patches, err := loadPatches(o.patchDir)
	if err != nil {
		return nil, err
	}
	inlineFiles, err := generateInlineFiles(o, puregoSrc, puregoVersion, patches)
	if err != nil {
		return nil, err
	}
	if err := patches.unused(); err != nil {
		return nil, err
	}
	plan = append(plan, inlineFiles...)
	bsdNote, err := bsdFakecgoSection(o, targets)
	if err != nil {
		return nil, err
	}
	plan = append(plan,
		plannedFile{name: "go.mod.fragment", origin: "emit:go.mod", content: emitInlineGoModFragment()},
		plannedFile{name: "README.inline.md", origin: "emit:inline-readme", content: emitInlineReadme(puregoVersion, patches, targets, bsdNote)},
	)
	if o.withWrappers {
		content, err := generateWrappers(src, o)
		if err != nil {
			return nil, err
		}
		plan = append(plan, plannedFile{name: "calls.go", origin: "gen:ffi-callgen", content: content})
	}
	if o.withConformance {
		conf, err := planConformance(o, src)
		if err != nil {
			return nil, err
		}
		plan = append(plan, conf...)
	}

	// Narrowing happens last, over the whole plan, so the build constraints on
	// every emitted file — copied, generated, and conformance alike — are read by
	// one mechanism rather than by a rule per emitter.
	plan, err = targets.prune(plan)
	if err != nil {
		return nil, err
	}
	if err := patches.prunedOutput(plan); err != nil {
		return nil, err
	}
	return plan, nil
}

func resolveFFISource(o options) (string, error) {
	dir := o.src
	if dir == "" {
		var err error
		if dir, err = goListModuleDir(o.mod, "github.com/tmc/ffi"); err != nil {
			return "", fmt.Errorf("resolve tmc/ffi source from -mod: %w", err)
		}
	}
	clean, err := cleanDir(dir)
	if err != nil {
		return "", err
	}
	warnUnknownSources(clean)
	return clean, nil
}

// knownSources is every file any tier can eject. It exists for warnUnknownSources,
// which is why it is a union rather than per-mode: a file this binary knows about at
// all is one it was built after.
func knownSources() map[string]bool {
	known := map[string]bool{"register_func.go": true}
	for _, list := range [][]string{linknameBridgeFiles, loaderFiles, inlineBridgeFiles, registerFiles} {
		for _, name := range list {
			known[name] = true
		}
	}
	return known
}

// warnUnknownSources reports source files this binary has no tier for.
//
// The lists above are compiled in, while their contents are read from src at run
// time, so the two can disagree in exactly one direction: a binary older than the
// tree it is ejecting from silently omits whatever was added since. That failure is
// invisible at the eject — the output builds, it is just missing a tier — and
// surfaces later as an undefined identifier in the consumer.
//
// A file the tree has and no list names is the observable form of that skew, and it
// needs no version stamp to detect. It is a warning rather than an error because a
// scratch file in a working tree is not a reason to refuse to eject.
func warnUnknownSources(src string) {
	unknown := unknownSources(src)
	if len(unknown) > 0 {
		fmt.Fprintf(os.Stderr, "ffi-eject: warning: %s contains %d file(s) no tier of this binary "+
			"knows about: %s\nffi-eject: this binary is probably older than that source tree; "+
			"rebuild it from the same tree before trusting the output\n",
			src, len(unknown), strings.Join(unknown, ", "))
	}
}

// unknownSources returns the buildable files in src that no tier list names.
func unknownSources(src string) []string {
	entries, err := os.ReadDir(src)
	if err != nil {
		return nil
	}
	known := knownSources()
	var unknown []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if !strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, ".s") {
			continue
		}
		if !known[name] {
			unknown = append(unknown, name)
		}
	}
	return unknown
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

func copyBridgeFile(src, name, pkg, stamp string) (string, error) {
	path := filepath.Join(src, name)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if filepath.Ext(name) != ".go" {
		// Go assembly takes // comments too, so the same stamp works on stub.s.
		return stamp + string(data), nil
	}
	if !packageLineRE.Match(data) {
		return "", fmt.Errorf("%s: missing package ffi declaration", path)
	}
	return stamp + string(packageLineRE.ReplaceAll(data, []byte("package "+pkg))), nil
}

// stamp is the provenance banner prepended to every file ffi-eject copies out of
// tmc/ffi. A copied file is otherwise indistinguishable from hand-written code in
// the consumer's tree: nothing in it says it is generated, which version it came
// from, or how to refresh it. The versions are what make the banner useful — an
// ejected copy is pinned to an exact purego, and a reader diagnosing an ABI guard
// failure needs to know which pair this copy was cut against.
func stamp(o options, ffiVersion, puregoVersion string) string {
	var b strings.Builder
	b.WriteString("// Code generated by ffi-eject from github.com/tmc/ffi; DO NOT EDIT.\n")
	b.WriteString("//\n")
	fmt.Fprintf(&b, "// tmc/ffi:    %s\n", ffiVersion)
	fmt.Fprintf(&b, "// purego:     %s\n", puregoVersion)
	fmt.Fprintf(&b, "// ffi-eject:  %s\n", toolVersion())
	fmt.Fprintf(&b, "// regenerate: %s\n", regenCommand(o))
	b.WriteString("//\n")
	b.WriteString("// Local edits are lost on the next eject. Check this copy against upstream\n")
	b.WriteString("// with the same command plus -verify.\n\n")
	return b.String()
}

// regenCommand reconstructs the ffi-eject invocation that produced this output, so
// the banner carries a command a reader can run rather than a bare tool name. Only
// flags that change the emitted files appear; -src and -mod are resolution inputs
// that vary by checkout, and -n would defeat the purpose.
func regenCommand(o options) string {
	args := []string{"ffi-eject", "-o " + relToMod(o, o.out), "-pkg " + o.pkg}
	if o.mode != "linkname" {
		args = append(args, "-mode "+o.mode)
	}
	if o.prefix != "" {
		args = append(args, "-prefix "+o.prefix)
	}
	if o.targets != "" {
		args = append(args, "-target "+o.targets)
	}
	if o.patchDir != "" {
		args = append(args, "-patch "+relToMod(o, o.patchDir))
	}
	if o.withErrno {
		args = append(args, "-with-errno")
	}
	if o.withWrappers {
		args = append(args, "-with-wrappers")
		if o.callgenConfig != "" {
			args = append(args, "-callgen-config "+relToMod(o, o.callgenConfig))
		}
	}
	if o.withLoader {
		args = append(args, "-with-loader")
	}
	if o.withRegister {
		args = append(args, "-with-register")
	}
	if o.withFakecgo {
		args = append(args, "-with-fakecgo")
	}
	if o.withCallbacks {
		args = append(args, "-with-callbacks")
		// The table size only appears when it was asked for. A default-sized
		// table regenerates identically either way, and the shorter command is
		// the one a reader can check against the flag's documented default.
		if o.maxCallbacks != defaultMaxCallbacks {
			args = append(args, fmt.Sprintf("-max-callbacks %d", o.maxCallbacks))
		}
	}
	if !o.withConformance {
		args = append(args, "-with-conformance-tests=false")
	}
	return strings.Join(args, " ")
}

// toolVersion reports the revision ffi-eject itself was built from, read from the
// binary's own build info rather than from the filesystem. It answers a different
// question than the tmc/ffi line above: that one names the source these files were
// copied from, this one names the tool that emitted the generated ones — the ABI
// guard, the wrappers, this banner. The two diverge whenever -src points at a
// checkout other than the one the tool was built from, which is exactly when a
// reader needs to know.
func toolVersion() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "(unknown)"
	}
	var rev, modified string
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if rev == "" {
		// go test binaries and builds with -buildvcs=false carry no stamp.
		return "(unstamped)"
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if modified == "true" {
		return rev + "-dirty"
	}
	return rev
}

// gitDescribe names the commit in dir, with -dirty appended when the checkout has
// uncommitted changes. The dirty marker is the load-bearing part: an eject from a
// modified tree is not reproducible from the named commit, and the banner has to say
// so rather than imply a clean provenance it cannot support. Returns "" when dir is
// not a git checkout or git is unavailable, which is not an error — ejecting from a
// tarball is legitimate.
func gitDescribe(dir string) string {
	cmd := exec.Command("git", "describe", "--tags", "--always", "--abbrev=12")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	rev := strings.TrimSpace(string(out))
	if rev == "" {
		return ""
	}
	if gitDirty(dir) {
		rev += "-dirty"
	}
	return rev
}

// gitDirty reports whether dir has any uncommitted state, untracked files included.
// That is wider than git describe --dirty, which consults only the index, and it
// matches what the Go toolchain stamps into build info — so the two revision lines in
// the banner agree on what dirty means. The wider definition is also the right one
// here: an untracked file in the source tree can change what the tool emits, so a
// reader cannot assume the named commit reproduces this output.
func gitDirty(dir string) bool {
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return len(bytes.TrimSpace(out)) > 0
}

// relToMod rewrites a path into one relative to the consumer module root, so the
// regenerate line in the banner is a command any checkout can run from its own
// module root rather than a transcript of one machine's filesystem or of the
// directory ffi-eject happened to run in. A path outside the module becomes
// absolute, and an unresolvable one is left alone: a wrong relative path is worse
// than an honest absolute one.
func relToMod(o options, path string) string {
	if o.mod == "" {
		return path
	}
	root, err := filepath.Abs(o.mod)
	if err != nil {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return abs
	}
	return rel
}

// resolveFFIVersion reports the version of the tmc/ffi being ejected. It is the
// banner's answer to "what is this a copy of", so it has to name something a reader
// can check out. An eject from a local -src directory has no module version, but it
// almost always has a git checkout, and git describe names the commit; recording the
// directory path instead would say only which machine ran the tool.
func resolveFFIVersion(o options) string {
	if o.src != "" {
		if v := gitDescribe(o.src); v != "" {
			return v
		}
		return "(local, no git revision)"
	}
	v, err := goListModuleVersion(o.mod, "github.com/tmc/ffi")
	if err != nil || v == "" {
		return "(unknown)"
	}
	return v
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

func resolvePurego(o options) (dir, version string, err error) {
	dir, err = goListModuleDir(o.mod, puregoPath)
	if err != nil {
		return "", "", fmt.Errorf("resolve purego source from -mod: %w", err)
	}
	// go list reports an empty Dir, with no error, for a module that is required but
	// not present in the module cache. Inline mode vendors purego's trampoline from
	// that directory, so an empty one is fatal — and left unchecked it surfaces four
	// frames later as "stat : no such file or directory".
	if dir == "" {
		return "", "", fmt.Errorf("%s is required by %s but not in the module cache; run go mod download %s", puregoPath, o.mod, puregoPath)
	}
	version = o.puregoVersion
	if version == "" {
		version, err = goListModuleVersion(o.mod, puregoPath)
		if err != nil {
			return "", "", fmt.Errorf("resolve purego version from -mod: %w", err)
		}
	}
	if version == "" {
		return "", "", fmt.Errorf("%s has no module version; pass -purego-version", puregoPath)
	}
	dir, err = cleanDir(dir)
	if err != nil {
		return "", "", err
	}
	return dir, version, nil
}

func goListModuleDir(modDir, module string) (string, error) {
	return goListModuleField(modDir, module, "{{.Dir}}")
}

func goListModuleVersion(modDir, module string) (string, error) {
	return goListModuleField(modDir, module, "{{.Version}}")
}

// goListMainModuleField queries a field of the module whose go.mod encloses
// modDir, rather than of a named dependency. It sets GOWORK=off: in workspace
// mode go list -m reports every module in the workspace, one per line, and the
// question here is about one of them.
func goListMainModuleField(modDir, format string) (string, error) {
	cmd := exec.Command("go", "list", "-m", "-f", format)
	cmd.Dir = modDir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("go list -m: %w\n%s", err, bytes.TrimSpace(out))
	}
	return strings.TrimSpace(string(out)), nil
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

// vendorHeaderName is the output name for a vendored upstream header. Vendored
// artifacts all share the vendor_ prefix, so the copy is greppable and -verify's
// stale check sees them; the #include lines are rewritten to match.
func vendorHeaderName(upstream string) string { return "vendor_" + upstream }

// vendorHeaders returns a plannedFile for every non-toolchain header the assembly
// in s includes. purego's sys_amd64.s includes abi_amd64.h, which lives in the
// purego module and not on the assembler's include path, so an ejected copy
// without it fails to assemble on every amd64 target. A missing header is an
// error rather than a skip: the alternative is emitting assembly that cannot be
// assembled, which is exactly what shipped before this existed.
//
// seen records headers already planned, so two sources including the same header
// plan it once.
func vendorHeaders(s, puregoSrc, puregoVersion string, seen map[string]bool, patches *patchSet) ([]plannedFile, error) {
	var out []plannedFile
	for _, h := range vendorcore.LocalIncludes(s) {
		if seen[h] {
			continue
		}
		seen[h] = true
		src := filepath.Join(puregoSrc, h)
		body, err := os.ReadFile(src)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", h, err)
		}
		content, patched, err := patches.apply(h, string(body))
		if err != nil {
			return nil, err
		}
		note := "Assembly header required by the vendored trampoline."
		if patched {
			note += " " + patchNote(h)
		}
		// Headers hold macros, not linker symbols, so they are copied without the
		// symbol prefixing the assembly gets. Assembly comments are //, so the
		// provenance banner is valid in a .h the assembler preprocesses.
		out = append(out, plannedFile{
			name:    vendorHeaderName(h),
			origin:  originPrefix(patched) + "copy:" + src,
			content: inlineHeader(puregoVersion, note) + "\n" + content,
		})
	}
	return out, nil
}

func generateInlineFiles(o options, puregoSrc, puregoVersion string, patches *patchSet) ([]plannedFile, error) {
	var out []plannedFile
	seenHeaders := make(map[string]bool)
	for _, arch := range []string{"amd64", "arm64"} {
		upstream := "sys_" + arch + ".s"
		body, err := os.ReadFile(filepath.Join(puregoSrc, upstream))
		if err != nil {
			return nil, fmt.Errorf("read purego %s: %w", upstream, err)
		}
		// Patches apply to pristine upstream, before slicing and prefixing, so
		// they are written against the purego source a reviewer can diff them
		// against rather than against ffi-eject's output.
		src, patched, err := patches.apply(upstream, string(body))
		if err != nil {
			return nil, err
		}
		// On amd64 callbackasm1 lives below the syscallX trampoline in this same
		// file, and the default slice cuts it off. -with-callbacks keeps it: that
		// is the whole of the amd64 half of vendoring the callback trampoline.
		// arm64's lives in a different file entirely, handled in planCallbacks.
		slice := vendorcore.SliceTrampoline
		if o.withCallbacks {
			slice = vendorcore.SliceTrampolineWithCallbacks
		}
		kept, err := slice(src)
		if err != nil {
			return nil, fmt.Errorf("slice purego %s: %w", upstream, err)
		}
		note := "purego syscallX trampoline, prefixed for inline ffi-eject output."
		if o.withCallbacks {
			note = "purego syscallX and callbackasm1 trampolines, prefixed for inline ffi-eject output."
		}
		origin := "slice:" + filepath.Join(puregoSrc, upstream)
		if patched {
			note += " " + patchNote(upstream)
		}
		origin = originPrefix(patched) + origin
		headers, err := vendorHeaders(kept, puregoSrc, puregoVersion, seenHeaders, patches)
		if err != nil {
			return nil, fmt.Errorf("vendor headers for purego sys_%s.s: %w", arch, err)
		}
		out = append(out, headers...)
		kept = vendorcore.RenameIncludes(kept, vendorHeaderName)

		out = append(out, plannedFile{
			name:    "vendor_sys_" + arch + ".s",
			origin:  origin,
			content: inlineHeader(puregoVersion, note) + "\n" + vendorcore.ApplyPrefix(o.prefix, kept),
		})
	}

	stubs, err := os.ReadFile(filepath.Join(puregoSrc, "dlfcn_stubs.s"))
	if err != nil {
		return nil, fmt.Errorf("read purego dlfcn_stubs.s: %w", err)
	}
	stubsSrc, stubsPatched, err := patches.apply("dlfcn_stubs.s", string(stubs))
	if err != nil {
		return nil, err
	}
	// Upstream uses its cgo loader on ELF when cgo is enabled and excludes
	// these stubs. Inline mode always uses our assembly-backed loader, so its
	// stubs must remain available in both cgo configurations.
	const upstreamTag = "//go:build darwin || !cgo && (freebsd || linux || netbsd) && !faketime"
	const inlineTag = "//go:build darwin || (freebsd || linux || netbsd) && !faketime"
	if !strings.Contains(stubsSrc, upstreamTag+"\n") {
		return nil, fmt.Errorf("purego dlfcn_stubs.s build constraint changed; review inline loader coverage")
	}
	stubsSrc = strings.Replace(stubsSrc, upstreamTag, inlineTag, 1)
	stubsSrc = vendorcore.StripSPDX(stubsSrc)
	stubHeaders, err := vendorHeaders(stubsSrc, puregoSrc, puregoVersion, seenHeaders, patches)
	if err != nil {
		return nil, fmt.Errorf("vendor headers for purego dlfcn_stubs.s: %w", err)
	}
	out = append(out, stubHeaders...)
	stubsSrc = vendorcore.RenameIncludes(stubsSrc, vendorHeaderName)
	stubsNote := "Prefixed dlfcn stubs. ELF stubs remain enabled with cgo and call the unprefixed C linker symbols."
	stubsOrigin := "copy:" + filepath.Join(puregoSrc, "dlfcn_stubs.s")
	if stubsPatched {
		stubsNote += " " + patchNote("dlfcn_stubs.s")
	}
	stubsOrigin = originPrefix(stubsPatched) + stubsOrigin
	stubsSrc = vendorcore.ApplyPrefix(o.prefix, stubsSrc)
	// On ELF, cgo records dlopen and its peers under their C names. Calling a
	// separate prefixed dynamic alias leaves an unresolved SDYNIMPORT when
	// linking beside a cgo package such as stock purego's loader. Keep only
	// our TEXT entry points prefixed; share the actual C linker symbols.
	for _, name := range []string{"dlopen", "dlsym", "dlerror", "dlclose"} {
		jump := "\tJMP " + o.prefix + "purego_" + name + "(SB)"
		if strings.Count(stubsSrc, jump) != 1 {
			return nil, fmt.Errorf("purego dlfcn_stubs.s %s jump changed; review inline loader target", name)
		}
		stubsSrc = strings.ReplaceAll(stubsSrc, jump, "#ifdef GOOS_darwin\n"+jump+"\n#else\n\tJMP "+name+"(SB)\n#endif")
	}

	out = append(out, plannedFile{
		name:    "vendor_dlfcn_stubs.s",
		origin:  stubsOrigin,
		content: inlineHeader(puregoVersion, stubsNote) + "\n" + stubsSrc,
	})

	if o.withCallbacks {
		cb, err := planCallbacks(o, puregoSrc, puregoVersion, patches, seenHeaders)
		if err != nil {
			return nil, err
		}
		out = append(out, cb...)
	}

	out = append(out,
		plannedFile{name: "dispatch_inline.go", origin: "emit:inline-dispatch", content: emitDispatchInline(o.pkg)},
		plannedFile{name: "vendor_loader_unix.go", origin: "emit:inline-loader", content: emitVendorLoaderUnix(o.pkg, o.prefix)},
		plannedFile{name: "vendor_loader_error.go", origin: "emit:inline-loader-errors", content: emitVendorLoaderError(o.pkg)},
	)

	// One dynamic-import file per GOOS, each naming the libc symbols for one
	// system. They are emitted unconditionally and pruned afterwards by -target,
	// like every other file: the build tags decide, not this loop. These are the
	// bulk of what a narrowed eject drops.
	dlfcn := []struct {
		goos, note string
		emit       func(string) string
	}{
		{"darwin", "Darwin dynamic imports for inline mode. This is the proven inline target.", emitDlfcnDarwin},
		{"linux", "Linux dynamic imports for inline mode, using the C linker symbol names for cgo coexistence.", emitDlfcnLinux},
		{"freebsd", "FreeBSD dynamic imports for inline mode. Emitted for build coverage; coexistence is not yet proven.", emitDlfcnFreeBSD},
		{"netbsd", "NetBSD dynamic imports for inline mode. Emitted for build coverage; coexistence is not yet proven.", emitDlfcnNetBSD},
	}
	for _, d := range dlfcn {
		content := vendorcore.ApplyPrefix(o.prefix, d.emit(o.pkg))
		if d.goos != "darwin" {
			for _, name := range []string{"dlopen", "dlsym", "dlerror", "dlclose"} {
				content = vendorcore.ReplaceWholeWord(content, o.prefix+"purego_"+name, name)
			}
		}
		out = append(out, plannedFile{
			name:    "vendor_dlfcn_" + d.goos + ".go",
			origin:  "emit:inline-dlfcn-" + d.goos,
			content: inlineHeader(puregoVersion, d.note) + "\n" + content,
		})
	}

	if o.withErrno {
		out = append(out, planErrno(o)...)
	}

	cgo0Note := "CGO_ENABLED=1 bootstrap for runtime.cgocall. CGO_ENABLED=0 fakecgo is not vendored."
	if o.withFakecgo {
		cgo0Note = "CGO_ENABLED=1 bootstrap for runtime.cgocall. CGO_ENABLED=0 uses the vendored " + fakecgoDir + "."
	}
	out = append(out,
		plannedFile{name: "vendor_cgo.go", origin: "emit:inline-cgo", content: inlineHeader(puregoVersion, cgo0Note) + "\n" + emitVendorCgo(o.pkg)},
		plannedFile{name: "vendor_cgo_ready.go", origin: "emit:inline-cgo-ready", content: emitInlineCgoReady(o.pkg, o.withFakecgo)},
	)

	if !o.withFakecgo {
		// Without -with-fakecgo, under CGO_ENABLED=0 there is no runtime.cgocall
		// bootstrap unless another package in the binary (such as stock purego)
		// links fakecgo. vendor_cgo0_stub.go probes runtime.iscgo so entry points
		// return ErrCgoDisabled instead of panicking at package init.
		out = append(out,
			plannedFile{name: "vendor_cgo0_stub.go", origin: "emit:inline-cgo0-stub", content: emitInlineCgoZeroStub(o.pkg)},
		)
		return out, nil
	}

	fakecgoFiles, err := planFakecgo(puregoSrc, puregoVersion)
	if err != nil {
		return nil, err
	}
	importPath, err := ejectedImportPath(o)
	if err != nil {
		return nil, fmt.Errorf("resolve the ejected package's import path (needed by -with-fakecgo for the blank import): %w", err)
	}
	out = append(out, plannedFile{
		name:    "vendor_fakecgo_import.go",
		origin:  "emit:inline-fakecgo-import",
		content: emitFakecgoImport(o.pkg, importPath),
	})
	return append(out, fakecgoFiles...), nil
}

func inlineHeader(puregoVersion, note string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// Code generated by ffi-eject from %s %s; DO NOT EDIT.\n", puregoPath, puregoVersion)
	if note != "" {
		fmt.Fprintf(&b, "// %s\n", note)
	}
	return b.String()
}

// emitGoModFragment returns the require line the consumer must have so the
// linkname target resolves. The //go:linkname to purego.syscallXABI0 has no semver
// contract, so an unvetted bump could silently drift the ABI (design R1). A require
// line is only a minimum, though; purego_version_gate.go is what holds a
// downstream build to the exact version.
func emitGoModFragment(puregoVersion string) string {
	return fmt.Sprintf(
		"// ffi-eject linkname mode requires stock purego %[1]s exactly.\n"+
			"// go.mod can only state a minimum, so purego_version_gate.go panics at\n"+
			"// init if a build links any other version. A bump must be accompanied by\n"+
			"// re-ejecting and re-running the ejected ABI-guard test.\n"+
			"require github.com/ebitengine/purego %[1]s\n", puregoVersion)
}

func emitInlineGoModFragment() string {
	return "// ffi-eject inline mode vendors the syscall trampoline and dlfcn loader.\n" +
		"// It requires no github.com/ebitengine/purego module dependency.\n"
}

// bsdFakecgoSection returns the README section describing the -gcflags line a
// FreeBSD build of a -with-fakecgo ejection needs, or "" when it does not apply.
//
// purego's fakecgo carries //go:cgo_export_dynamic in its FreeBSD file, which the
// compiler rejects outside cgo-generated code unless the package is compiled with
// -std. Upstream documents this as a build requirement rather than treating it as
// a bug, and passes the flag in its own CI. An ejected copy inherits the
// requirement but not the documentation, and the flag has to name the ejected
// package's path rather than purego's — which is why this is emitted rather than
// written once in a static README.
func bsdFakecgoSection(o options, targets *targetSet) (string, error) {
	if !o.withFakecgo {
		return "", nil
	}
	var bsd bool
	for _, t := range targets.list() {
		if strings.HasPrefix(t, "freebsd/") {
			bsd = true
		}
	}
	if !bsd {
		return "", nil
	}
	importPath, err := ejectedImportPath(o)
	if err != nil {
		return "", fmt.Errorf("resolve the ejected package's import path (needed for the FreeBSD -gcflags note): %w", err)
	}
	return fmt.Sprintf(`

## FreeBSD

The vendored fakecgo declares //go:cgo_export_dynamic, which the compiler allows
only in cgo-generated code. A FreeBSD build therefore needs the vendored package
compiled with -std:

  go build -gcflags="%s=-std" ./...

Without it the build fails with "//go:cgo_export_dynamic environ only allowed in
cgo-generated code". This is inherited from purego, which documents the same
requirement for its own internal/fakecgo and passes the flag in its CI. NetBSD
does not declare the directive and builds without the flag.
`, importPath+"/"+fakecgoDir), nil
}

func emitInlineReadme(puregoVersion string, patches *patchSet, targets *targetSet, bsdNote string) string {
	return fmt.Sprintf(`# ffi-eject inline mode

This package was ejected in inline mode from purego %s. It vendors purego's
syscallX trampoline and dlfcn loader stubs with a caller-provided symbol prefix,
so the package has no github.com/ebitengine/purego dependency and can coexist in
one binary with stock purego.

With -with-register, register_func.go supplies the local, error-returning
RegisterFunc API for linux/arm64, darwin/arm64 and the System V amd64 platforms.
This is tmc/ffi code copied with its source provenance, not a patch to purego
RegisterFunc. On arm64, small non-HFA structs are copied as complete integer
memory chunks, including a partial final word; on amd64, struct eightbytes are
classified INTEGER or SSE and overflow goes on the stack. Unsupported signatures
return an error and leave the destination unchanged; consumers must check that
error and must not fall back to stock registration. Strings, slices, callbacks as
arguments and pointer fields in structs are unsupported everywhere; so are HFA,
structs over 16 bytes and register exhaustion on arm64, and struct results in two
SSE registers on amd64. NewCallback is a separate
-with-callbacks tier. Go and C layouts must match, including padding.

The inline coexistence gate has run on darwin/amd64, darwin/arm64 and linux/arm64.
The loader regression covers runtime/cgo, fakecgo, and stock-purego coexistence.
On ELF the local assembly stubs are prefixed, but their C import names are shared
with cgo's linker symbols. The stubs remain enabled with cgo: excluding them would
make the loader call a data address. FreeBSD and NetBSD remain build-only targets.

By default inline mode requires CGO_ENABLED=1. It vendors the syscall trampoline and
dlfcn loader but not purego's fakecgo, so under CGO_ENABLED=0 there is no
runtime.cgocall bootstrap; the emitted vendor_cgo0_stub.go probes runtime.iscgo so
Open, Sym, Close, and RegisterFunc return ErrCgoDisabled instead of panicking at
package init.

-with-fakecgo lifts that restriction by vendoring purego's internal/fakecgo into
internal/fakecgo, which replaces the stub. Unlike the trampoline, that copy is not
symbol-prefixed and cannot be: the Go runtime resolves _cgo_init, runtime.iscgo and
runtime.set_crosscall2 by fixed name, so prefixing them disconnects the bootstrap
rather than relocating it. A binary therefore holds exactly one fakecgo, and an
ejected package built with this flag cannot coexist with stock purego — the link
fails with a duplicated-definition error naming the symbol. For a CGO_ENABLED=0
build that keeps purego as a dependency, use linkname mode instead.
%s%s%s`, puregoVersion, bsdNote, targets.readmeSection(), patches.readmeSection())
}

func emitDispatchInline(pkg string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `// Code generated by ffi-eject; DO NOT EDIT.
// dispatch_inline.go binds the ffi funnel to this package's vendored syscallX
// trampoline. It has no third-party //go:linkname into purego.

//go:build ((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || (windows && arm64)

package %s

import (
	"sync"
	"unsafe"
)

type syscallArgs struct {
	fn, a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11, a12, a13, a14, a15                uintptr
	a16, a17, a18, a19, a20, a21, a22, a23, a24, a25, a26, a27, a28, a29, a30, a31, a32 uintptr
	f1, f2, f3, f4, f5, f6, f7, f8                                                      uintptr
	arm64_r8                                                                            uintptr
}

// runtime_cgocall is deliberately NOT marked //go:noescape. Its arg must escape to
// the heap: the trampoline writes results back into the pointed-to struct, and on a
// Go->C->Go path a nested callback can grow the goroutine stack mid-call, relocating
// any stack-resident struct — so the trampoline would write to the stale address and
// the post-cgocall read would return garbage. A heap address is stable across stack
// growth; dispatch obtains that storage from a pool so steady-state calls do not
// allocate.
//
//go:linkname runtime_cgocall runtime.cgocall
func runtime_cgocall(fn uintptr, arg unsafe.Pointer) int32

// syscallXABI0 is the address of the vendored package-local syscallX trampoline.
// vendor_sys_*.s defines it with DATA ·syscallXABI0(SB), so no purego linkname is
// involved.
var syscallXABI0 uintptr

// syscallArgsPool keeps each active trampoline argument block in distinct heap
// storage. An entry remains checked out through the C call and result copy, so a
// reentrant call receives a different entry.
var syscallArgsPool = sync.Pool{New: func() any { return new(syscallArgs) }}

// dispatch fills a pooled shadow struct with the integer and floating-point
// register files, invokes the trampoline tramp (syscallXABI0, or with -with-errno
// syscallXErrnoABI0 for CallErrno on linux), copies the result registers,
// and only then returns the block to the pool.
func dispatch(tramp, fn uintptr, ints *[MaxArgs]uintptr, floats *[8]uintptr) (r1, r2, r3, rf1 uintptr) {
	if !cgoReady() {
		panic(ErrCgoDisabled)
	}
	s := syscallArgsPool.Get().(*syscallArgs)
	*s = syscallArgs{
		fn: fn,
		a1: ints[0], a2: ints[1], a3: ints[2], a4: ints[3],
		a5: ints[4], a6: ints[5], a7: ints[6], a8: ints[7],
		a9: ints[8], a10: ints[9], a11: ints[10], a12: ints[11],
		a13: ints[12], a14: ints[13], a15: ints[14], a16: ints[15],
		a17: ints[16], a18: ints[17], a19: ints[18], a20: ints[19],
		a21: ints[20], a22: ints[21], a23: ints[22], a24: ints[23],
		a25: ints[24], a26: ints[25], a27: ints[26], a28: ints[27],
		a29: ints[28], a30: ints[29], a31: ints[30], a32: ints[31],
		f1: floats[0], f2: floats[1], f3: floats[2], f4: floats[3],
		f5: floats[4], f6: floats[5], f7: floats[6], f8: floats[7],
		arm64_r8: 0,
	}
	runtime_cgocall(tramp, unsafe.Pointer(s))
	r1, r2, r3, rf1 = s.a1, s.a2, s.a3, s.f1
	syscallArgsPool.Put(s)
	return
}
`, pkg)
	return b.String()
}

func emitVendorLoaderUnix(pkg, prefix string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `// Code generated by ffi-eject; DO NOT EDIT.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)

package %s

import "unsafe"

//go:linkname %sdlopen %sdlopen
var %sdlopen uint8
var dlopenABI0 = uintptr(unsafe.Pointer(&%sdlopen))

//go:linkname %sdlsym %sdlsym
var %sdlsym uint8
var dlsymABI0 = uintptr(unsafe.Pointer(&%sdlsym))

//go:linkname %sdlclose %sdlclose
var %sdlclose uint8
var dlcloseABI0 = uintptr(unsafe.Pointer(&%sdlclose))

func Open(path string) (uintptr, error) {
	if !cgoReady() {
		return 0, ErrCgoDisabled
	}
	b := append([]byte(path), 0)
	var args [MaxArgs]uintptr
	args[0] = uintptr(unsafe.Pointer(&b[0]))
	args[1] = rtldNow | rtldGlobal
	r1, _, _ := Call(dlopenABI0, 2, &args, 0)
	runtimeKeepAlive(b)
	if r1 == 0 {
		return 0, errDlopen(path)
	}
	return r1, nil
}

func Sym(handle uintptr, name string) (uintptr, error) {
	if !cgoReady() {
		return 0, ErrCgoDisabled
	}
	b := append([]byte(name), 0)
	var args [MaxArgs]uintptr
	args[0] = handle
	args[1] = uintptr(unsafe.Pointer(&b[0]))
	r1, _, _ := Call(dlsymABI0, 2, &args, 0)
	runtimeKeepAlive(b)
	if r1 == 0 {
		return 0, errDlsym(name)
	}
	return r1, nil
}

func Close(handle uintptr) error {
	if !cgoReady() {
		return ErrCgoDisabled
	}
	var args [MaxArgs]uintptr
	args[0] = handle
	Call(dlcloseABI0, 1, &args, 0)
	return nil
}
`, pkg, prefix, prefix, prefix, prefix, prefix, prefix, prefix, prefix, prefix, prefix, prefix, prefix)
	return b.String()
}

func emitVendorLoaderError(pkg string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `// Code generated by ffi-eject; DO NOT EDIT.

//go:build darwin || freebsd || linux || netbsd

package %s

import (
	"errors"
	"runtime"
)

func runtimeKeepAlive(b []byte) { runtime.KeepAlive(b) }

func errDlopen(path string) error { return errors.New("ffi: dlopen failed: " + path) }
func errDlsym(name string) error  { return errors.New("ffi: symbol not found: " + name) }
`, pkg)
	return b.String()
}

func emitDlfcnDarwin(pkg string) string {
	return fmt.Sprintf(`//go:build darwin

package %s

const (
	rtldNow    = 0x2
	rtldGlobal = 0x8
)

//go:cgo_import_dynamic purego_dlopen dlopen "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic purego_dlsym dlsym "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic purego_dlerror dlerror "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic purego_dlclose dlclose "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic purego_error __error "/usr/lib/libSystem.B.dylib"
`, pkg)
}

func emitDlfcnLinux(pkg string) string {
	return fmt.Sprintf(`//go:build linux

package %s

const (
	rtldNow    = 0x00002
	rtldGlobal = 0x00100
)

//go:cgo_import_dynamic purego_dlopen dlopen "libdl.so.2"
//go:cgo_import_dynamic purego_dlsym dlsym "libdl.so.2"
//go:cgo_import_dynamic purego_dlerror dlerror "libdl.so.2"
//go:cgo_import_dynamic purego_dlclose dlclose "libdl.so.2"
`, pkg)
}

// planErrno returns the files -with-errno adds: CallErrno and the trampoline
// entry it calls through on linux.
//
// Stock purego's syscallX stores 0 in the errno slot on linux, and it stays
// unpatched, so Call and CallFloat pay nothing for the option. syscallXErrno, in
// a file of its own, calls syscallX and then __errno_location, on the same thread
// before anything else can run there, and stores the 32-bit errno in the slot.
// darwin's syscallX already captures errno, so CallErrno uses it directly.
func planErrno(o options) []plannedFile {
	const gen = "// Code generated by ffi-eject for -with-errno; DO NOT EDIT.\n\n"
	out := []plannedFile{
		{name: "call_errno.go", origin: "emit:inline-call-errno", content: gen + emitCallErrno(o.pkg)},
		{name: "vendor_errno_darwin.go", origin: "emit:inline-errno-darwin", content: gen + emitErrnoDarwin(o.pkg)},
		{name: "vendor_errno_linux.go", origin: "emit:inline-errno-linux", content: gen + emitErrnoLinux(o.pkg)},
	}
	for _, arch := range []string{"amd64", "arm64"} {
		out = append(out, plannedFile{
			name:    "vendor_errno_linux_" + arch + ".s",
			origin:  "emit:inline-errno-linux-" + arch,
			content: gen + emitErrnoAsm(o.prefix, arch),
		})
	}
	return out
}

func emitCallErrno(pkg string) string {
	return fmt.Sprintf(`//go:build (darwin || linux) && (amd64 || arm64)

package %s

// CallErrno is like [Call] but returns the errno the C function left behind, for
// functions that report failure through it. errno is read right after fn
// returns, on the same thread, before any other C call can change it. Like errno
// itself, it means something only when r1 says the call failed.
//
// Only calls made through CallErrno pay to read errno: on linux it costs one
// extra libc call, and [Call] does not read errno there at all. On darwin every
// call already reads it, and CallErrno returns what Call returns as r3.
func CallErrno(fn uintptr, n int, args *[MaxArgs]uintptr, floatMask uint32) (r1, r2 uintptr, errno int32) {
	var r3 uintptr
	r1, r2, r3, _ = route(errnoTrampoline(), fn, n, args, floatMask, 0)
	return r1, r2, int32(r3)
}
`, pkg)
}

func emitErrnoDarwin(pkg string) string {
	return fmt.Sprintf(`//go:build darwin && (amd64 || arm64)

package %s

// errnoTrampoline returns the trampoline CallErrno calls through. darwin's
// syscallX reads errno after every call, so it is the plain one.
func errnoTrampoline() uintptr { return syscallXABI0 }
`, pkg)
}

// emitErrnoLinux returns the Go half of the linux errno trampoline.
//
// The address of __errno_location comes from dlsym at init rather than from a
// //go:cgo_import_dynamic the assembly calls directly. That direct call links
// internally, but under external linking — which any other cgo package in the
// binary forces, stock purego included — the Go linker rejects a call to a
// dynamic import that no cgo code also names. purego's own cgo package names
// dlopen and its peers, which is all that lets the loader stubs link there;
// nothing names __errno_location.
func emitErrnoLinux(pkg string) string {
	return fmt.Sprintf(`//go:build linux && (amd64 || arm64)

package %s

// syscallXErrnoABI0 is the address of syscallXErrno, which
// vendor_errno_linux_*.s defines with DATA ·syscallXErrnoABI0(SB).
var syscallXErrnoABI0 uintptr

// errnoLocation is the address of libc's int *__errno_location(void), which
// syscallXErrno calls after the C call returns. It is 0 until init resolves it,
// and syscallXErrno reports errno as 0 while it is.
var errnoLocation uintptr

func init() {
	if !cgoReady() {
		return
	}
	// Handle 0 is RTLD_DEFAULT: search every object already loaded, which
	// includes the libc this binary runs against.
	fn, err := Sym(0, "__errno_location")
	if err != nil {
		panic("%s: resolve __errno_location for -with-errno: " + err.Error())
	}
	errnoLocation = fn
}

// errnoTrampoline returns the trampoline CallErrno calls through.
func errnoTrampoline() uintptr { return syscallXErrnoABI0 }
`, pkg, pkg)
}

// emitErrnoAsm returns syscallXErrno for linux/arch. It wraps the vendored
// syscallX rather than copying it, so the two cannot drift, and its name carries
// the eject's prefix, as syscallX's does, because it is a global symbol.
func emitErrnoAsm(prefix, arch string) string {
	body := map[string]string{
		// A $16 frame plus the saved BP and return address keeps SP 16-byte
		// aligned at both calls, as asmcgocall leaves it for syscallX.
		"amd64": `TEXT SYMsyscallXErrno(SB), NOSPLIT, $16
	MOVQ DI, 0(SP)                // keep the argument block pointer
	CALL SYMsyscallX(SB)
	MOVQ ·errnoLocation(SB), AX   // int *__errno_location(void), or 0 until init
	TESTQ AX, AX
	JZ   done
	CALL AX
	MOVL (AX), AX                 // errno is a C int: load 32 bits, zero-extended
	MOVQ 0(SP), DI
	MOVQ AX, syscallArgs_a3(DI)   // save errno over syscallX's 0
done:
	XORL AX, AX
	RET
`,
		"arm64": `TEXT SYMsyscallXErrno(SB), NOSPLIT, $16
	MOVD  R0, 8(RSP)                // keep the argument block pointer
	BL    SYMsyscallX(SB)
	MOVD  ·errnoLocation(SB), R0    // int *__errno_location(void), or 0 until init
	CBZ   R0, done
	BL    (R0)
	MOVWU (R0), R0                  // errno is a C int: load 32 bits, zero-extended
	MOVD  8(RSP), R2
	MOVD  R0, syscallArgs_a3(R2)    // save errno over syscallX's 0
done:
	RET
`,
	}[arch]
	body = strings.ReplaceAll(body, "SYM", prefix)
	return `//go:build linux

#include "textflag.h"
#include "go_asm.h"

// ` + prefix + `syscallXErrno is ` + prefix + `syscallX followed by a read of the
// calling thread's errno into the errno slot. CallErrno reaches it through
// ·syscallXErrnoABI0; plain calls go straight to ` + prefix + `syscallX, which
// stores 0 there.
GLOBL ·syscallXErrnoABI0(SB), NOPTR|RODATA, $8
DATA ·syscallXErrnoABI0(SB)/8, $` + prefix + `syscallXErrno(SB)
` + body
}

func emitDlfcnFreeBSD(pkg string) string {
	return fmt.Sprintf(`//go:build freebsd

package %s

const (
	rtldNow    = 0x00000002
	rtldGlobal = 0x00000100
)

//go:cgo_import_dynamic purego_dlopen dlopen "libc.so.7"
//go:cgo_import_dynamic purego_dlsym dlsym "libc.so.7"
//go:cgo_import_dynamic purego_dlerror dlerror "libc.so.7"
//go:cgo_import_dynamic purego_dlclose dlclose "libc.so.7"
`, pkg)
}

func emitDlfcnNetBSD(pkg string) string {
	return fmt.Sprintf(`//go:build netbsd

package %s

const (
	rtldNow    = 0x00000002
	rtldGlobal = 0x00000100
)

//go:cgo_import_dynamic purego_dlopen dlopen "libc.so"
//go:cgo_import_dynamic purego_dlsym dlsym "libc.so"
//go:cgo_import_dynamic purego_dlerror dlerror "libc.so"
//go:cgo_import_dynamic purego_dlclose dlclose "libc.so"
`, pkg)
}

func emitVendorCgo(pkg string) string {
	return fmt.Sprintf(`//go:build cgo && (darwin || freebsd || linux || netbsd)

package %s

import _ "runtime/cgo"
`, pkg)
}

func emitInlineCgoReady(pkg string, withFakecgo bool) string {
	tag := "cgo && (((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || (windows && arm64))"
	if withFakecgo {
		tag = "((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || (windows && arm64)"
	}
	return fmt.Sprintf(`// Code generated by ffi-eject; DO NOT EDIT.

//go:build %s

package %s

func cgoReady() bool { return true }
`, tag, pkg)
}

// emitInlineCgoZeroStub returns a //go:build !cgo file for inline mode. Inline mode
// vendors the syscallX trampoline and dlfcn loader but NOT purego's internal/fakecgo,
// so under CGO_ENABLED=0 there is nothing to bootstrap runtime.cgocall unless another
// package in the binary links fakecgo. Rather than panicking at package init, probe
// runtime.iscgo via cgoReady so Open, Sym, Close, and RegisterFunc return
// ErrCgoDisabled.
func emitInlineCgoZeroStub(pkg string) string {
	return fmt.Sprintf(`// Code generated by ffi-eject; DO NOT EDIT.
// Inline mode does not vendor purego's fakecgo, so it has no runtime.cgocall
// bootstrap under CGO_ENABLED=0. Probe runtime.iscgo so entry points return
// ErrCgoDisabled instead of panicking at package init.

//go:build !cgo && (((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || (windows && arm64))

package %s

import (
	_ "unsafe" // for go:linkname
)

//go:linkname inlineIsCgo runtime.iscgo
var inlineIsCgo bool

func cgoReady() bool { return inlineIsCgo }
`, pkg)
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
	fmt.Fprintf(&b, "// syscallArgs layout the //go:linkname trampoline depends on.\n")
	fmt.Fprintf(&b, "//\n")
	fmt.Fprintf(&b, "// These checks are compile-time layout assertions only, so they need no\n")
	fmt.Fprintf(&b, "// dynamic loader and run on every trampoline platform. The cc-backed\n")
	fmt.Fprintf(&b, "// end-to-end call lives in abi_guard_ejected_unix_test.go, which is\n")
	fmt.Fprintf(&b, "// unix-only because it needs both a C compiler and dlopen.\n\n")
	fmt.Fprintf(&b, "//go:build ((amd64 || arm64) && (darwin || freebsd || linux || netbsd)) || (windows && arm64)\n\n")
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	fmt.Fprintf(&b, "import (\n")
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
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// emitABIGuardUnix returns the cc-backed half of the ABI guard: it builds a real
// 15-argument shared library, calls it twice through the ejected funnel, and checks
// the result. It is a separate unix-only file because it needs a C compiler and
// dlopen — neither of which the layout assertions require.
//
// It resolves the symbol with purego.Dlopen/Dlsym rather than the bridge's own
// Open/Sym, so the guard does not depend on the loader tier being ejected
// (-with-loader). In linkname mode purego is already a dependency, so this adds
// nothing the consumer did not already have.
func emitABIGuardUnix(pkg string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// Code generated by ffi-eject; DO NOT EDIT.\n")
	fmt.Fprintf(&b, "// End-to-end half of the ejected ABI guard; see abi_guard_ejected_test.go.\n\n")
	fmt.Fprintf(&b, "//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd)\n\n")
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	fmt.Fprintf(&b, "import (\n")
	fmt.Fprintf(&b, "\t\"os\"\n")
	fmt.Fprintf(&b, "\t\"os/exec\"\n")
	fmt.Fprintf(&b, "\t\"path/filepath\"\n")
	fmt.Fprintf(&b, "\t\"runtime\"\n")
	fmt.Fprintf(&b, "\t\"testing\"\n\n")
	fmt.Fprintf(&b, "\t\"github.com/ebitengine/purego\"\n")
	fmt.Fprintf(&b, ")\n\n")
	fmt.Fprintf(&b, "func TestEjectedABIReuse(t *testing.T) {\n")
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
	fmt.Fprintf(&b, "\th, err := purego.Dlopen(lib, purego.RTLD_NOW|purego.RTLD_GLOBAL)\n")
	fmt.Fprintf(&b, "\tif err != nil { tb.Fatal(err) }\n")
	fmt.Fprintf(&b, "\tfn, err := purego.Dlsym(h, sym)\n")
	fmt.Fprintf(&b, "\tif err != nil { tb.Fatal(err) }\n")
	fmt.Fprintf(&b, "\treturn fn\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// emitFakecgoAssert returns a //go:build !cgo source file that makes the linkname
// bridge's implicit dependency on purego's fakecgo bootstrap explicit and testable.
//
// Under CGO_ENABLED=0 the dispatch path calls runtime.cgocall, which only works
// because stock purego imports internal/fakecgo, whose init sets runtime.iscgo. The
// ejected dispatch_purego.go already blank-imports purego, so the bootstrap normally
// runs — but that is a contract on purego, not a guarantee: a purego reorganization
// that stops setting runtime.iscgo, or a build configuration that drops fakecgo's
// !cgo files, would leave the bootstrap un-run and the first foreign call would fail
// with a runtime "cgocall unavailable" fatal, with no eject-time signal. This file
// reads runtime.iscgo via //go:linkname at package init and panics with an
// actionable message if it is false, so a broken bootstrap surfaces at package init
// rather than at the first call. It tests the actual invariant (the cgo runtime is
// bootstrapped), not a fragile fakecgo-internal symbol, so it stays correct across
// fakecgo refactors that preserve the runtime.iscgo contract.
func emitFakecgoAssert(pkg string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// Code generated by ffi-eject; DO NOT EDIT.\n")
	fmt.Fprintf(&b, "// fakecgo_assert.go makes the linkname bridge's cgo=0 dependency on purego's\n")
	fmt.Fprintf(&b, "// fakecgo bootstrap explicit: under CGO_ENABLED=0 the dispatch path needs\n")
	fmt.Fprintf(&b, "// runtime.cgocall, which fakecgo enables by setting runtime.iscgo. If fakecgo\n")
	fmt.Fprintf(&b, "// is not linked in, this fails at package init instead of with a \"cgocall\n")
	fmt.Fprintf(&b, "// unavailable\" fatal at the first foreign call.\n\n")
	fmt.Fprintf(&b, "//go:build !cgo\n\n")
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	fmt.Fprintf(&b, "import (\n")
	fmt.Fprintf(&b, "\t_ \"unsafe\" // for go:linkname\n")
	fmt.Fprintf(&b, ")\n\n")
	fmt.Fprintf(&b, "// ejectedIsCgo aliases runtime.iscgo, which purego's fakecgo bootstrap sets to\n")
	fmt.Fprintf(&b, "// true under CGO_ENABLED=0. The link fails at build time if the runtime symbol\n")
	fmt.Fprintf(&b, "// is absent; the init check fails at startup if fakecgo did not run.\n")
	fmt.Fprintf(&b, "//\n")
	fmt.Fprintf(&b, "//go:linkname ejectedIsCgo runtime.iscgo\n")
	fmt.Fprintf(&b, "var ejectedIsCgo bool\n\n")
	fmt.Fprintf(&b, "func init() {\n")
	fmt.Fprintf(&b, "\tif !ejectedIsCgo {\n")
	fmt.Fprintf(&b, "\t\tpanic(\"%s: built with CGO_ENABLED=0 but purego's fakecgo bootstrap did not run \" +\n", pkg)
	fmt.Fprintf(&b, "\t\t\t\"(runtime.iscgo is false); the linkname bridge needs stock github.com/ebitengine/purego \" +\n")
	fmt.Fprintf(&b, "\t\t\t\"to be imported so its internal/fakecgo sets up runtime.cgocall\")\n")
	fmt.Fprintf(&b, "\t}\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}
