// ffi-eject copies tmc/ffi's zero-alloc C-call bridge into a consumer's
// internal/ffi package, so the consumer owns a local copy with no direct
// github.com/tmc/ffi dependency. It is the consumer-facing direction of the
// source rewriting in internal/vendorcore; the maintainer-facing direction
// (vendoring purego's trampoline INTO ffi) has not landed on main and lives on
// the spike/vendor-purego branch.
//
// Two modes select how the ejected code reaches purego's trampoline:
//
//   - linkname (default): the ejected bridge keeps its //go:linkname to
//     purego.syscallXABI0, so the consumer still imports STOCK purego (no
//     replace directive) but gets the zero-alloc funnel + generated wrappers.
//     Small footprint, no vendored assembly, every architecture purego supports.
//     go.mod can only require a minimum purego, so the eject also emits
//     purego_version_gate.go, which panics at package init if the binary links a
//     purego version other than the one the copy was ejected against. A build
//     with no build info, without purego, or with purego replaced by a local
//     directory is not checked.
//
//   - inline: additionally eject purego's syscallX trampoline asm + dlfcn loader
//     with symbol prefixing, so the consumer has NO purego dependency at all.
//     Requires -prefix. With -with-register, emits the local ARM64 RegisterFunc
//     marshaler instead of the stock reflection tier. Darwin-proven; the
//     Linux ARM64 loader is also tested; FreeBSD and NetBSD have build coverage
//     only. Higher maintenance than linkname.
//
// Inline mode vendors purego's assembly rather than linking against it, which
// makes local changes to that assembly possible: a fix not yet upstream, or a
// change that never will be because it is specific to this bridge. -patch names a
// directory of unified diffs, one <upstream-name>.patch per file (sys_amd64.s.patch,
// sys_arm64.s.patch, dlfcn_stubs.s.patch, abi_amd64.h.patch), applied by patch(1)
// to pristine upstream before slicing and symbol prefixing — so a patch is written
// against the purego source a reviewer can diff it against, not against ffi-eject's
// output.
//
// Patches apply with zero fuzz. A patch that no longer applies, or that names a
// file this eject does not vendor, fails the run: for assembly, a hunk that slides
// into the wrong place still assembles and then misbehaves at run time, and a patch
// that silently applies to nothing looks like a change that shipped and is not one.
// That is the point of carrying the delta as a patch instead of an edited copy — a
// purego bump either reproduces the change or stops and asks for a human. -verify
// must be given the same -patch directory, since it regenerates the plan to compare.
//
// -with-errno is the one such change tmc/ffi ships and tests itself. Stock purego
// stores 0 in the trampoline's errno slot on linux, so Call's r3 is 0 there; with
// the flag, the vendored trampoline on linux/amd64 and linux/arm64 calls
// __errno_location right after the C call, on the same thread, and returns the
// 32-bit errno as r3, as darwin already does. The cost is that one extra libc
// call per foreign call; nothing allocates. The change is carried as patches
// against sys_amd64.s and sys_arm64.s, applied like -patch's and before them, so
// a -patch for the same file composes with it unless their hunks overlap, and a
// purego bump that moves the code stops the eject. Every other GOOS assembles as
// upstream. Linkname mode reaches stock purego's trampoline and cannot patch it,
// so the flag is refused there.
//
// -target narrows an inline eject to a comma-separated list of GOOS/GOARCH pairs,
// so a consumer shipping only darwin/arm64 does not carry an amd64 trampoline, its
// ABI header, three dlfcn files, and the Windows halves — all of it code they would
// otherwise be on the hook to review and re-verify on every purego bump.
//
// Which files those are is decided by go list, run over the assembled plan once per
// selected target with CGO_ENABLED both on and off. The build constraints already
// say which platform each file serves; a table here saying it a second time would
// drift from them the first time a tag changed. Build tags on the files that remain
// are left as upstream wrote them, so a build for a pruned platform fails to link
// rather than failing to compile — re-run with a wider -target to get them back.
//
// By default the ejected package also gets the tmc/ffi conformance suite (the
// ffitest package, retargeted at the copy), so drift is caught behaviorally rather
// than only by comparing bytes with upstream: a hash says a file changed, the suite
// says whether anything broke. Only the tiers actually ejected are emitted. Pass
// -with-conformance-tests=false to skip it.
//
// The ejected set is the call bridge only. Open/Sym/Close are opt-in via
// -with-loader (linkname mode), because consumers typically resolve symbols with
// purego.Dlopen/Dlsym and never call them; the reflection tier is opt-in via
// -with-register on the same principle.
//
// Inline mode builds under CGO_ENABLED=1 unless -with-fakecgo also vendors purego's
// cgo bootstrap into internal/fakecgo. That copy is deliberately not symbol-prefixed
// and cannot be: the Go runtime resolves _cgo_init, runtime.iscgo and
// runtime.set_crosscall2 by fixed name, so a prefix would disconnect the bootstrap
// rather than relocate it. One binary therefore holds exactly one fakecgo, and
// linking such a package beside stock purego fails with a duplicated-definition
// error. Inline -with-register uses the local marshaler and adds no purego import.
//
// -with-callbacks adds the inbound direction: purego's callbackasm1 trampoline per
// architecture, a generated dispatch table sized by -max-callbacks, and a NewCallback
// with purego's signature. It is off by default because a consumer that only calls out
// of Go should not carry it. The trampoline re-enters Go through crosscall2, which the
// ejected package does not define and cannot rename — runtime/cgo supplies it under
// CGO_ENABLED=1 and fakecgo under 0, both by fixed name — so callbacks need one of
// those two, exactly as the rest of inline mode does. Struct arguments and returns in
// callbacks are refused at registration rather than misplaced at call time: they need
// inbound by-value classification that the callback tier does not implement.
//
// Every copied file carries a provenance banner naming the tmc/ffi and purego
// versions it was cut against and the command that regenerates it. Re-running that
// command with -verify compares the directory against upstream and exits non-zero
// on drift, which is the half the conformance suite cannot cover: a local edit that
// still passes the tests, and files upstream added after the eject.
//
// Usage:
//
//	ffi-eject -src <tmc/ffi dir> -o ./internal/ffi [-pkg ffi] [-mode linkname]
//	          [-prefix mlxffi_] [-with-wrappers -callgen-config m.json]
//	          [-target darwin/arm64,linux/amd64] [-patch ./purego-patches] [-with-errno]
//	          [-with-loader] [-with-register] [-with-fakecgo]
//	          [-with-callbacks [-max-callbacks 2000]]
//	          [-with-conformance-tests=false]
//	          [-purego-version <ver>] [-n] [-verify]
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("ffi-eject: ")

	var opt options
	flag.StringVar(&opt.src, "src", "", "tmc/ffi source directory to copy the bridge from (default: resolve from -mod)")
	flag.StringVar(&opt.mod, "mod", ".", "module dir whose pinned github.com/tmc/ffi + purego versions to read")
	flag.StringVar(&opt.out, "o", "", "output directory (the consumer's internal/ffi package); required")
	flag.StringVar(&opt.pkg, "pkg", "", "package name for the ejected code (default: basename of -o)")
	flag.StringVar(&opt.mode, "mode", "linkname", "how the ejected bridge reaches the trampoline: linkname|inline")
	flag.StringVar(&opt.prefix, "prefix", "", "fork-unique symbol prefix (inline mode) so the ejected code coexists with purego")
	flag.StringVar(&opt.targets, "target", "", "comma-separated GOOS/GOARCH pairs to emit for, e.g. darwin/arm64,linux/amd64 (inline mode; default: every supported platform)")
	flag.StringVar(&opt.patchDir, "patch", "", "directory of <upstream-name>.patch files to apply to purego's vendored assembly (inline mode)")
	flag.BoolVar(&opt.withErrno, "with-errno", false,
		"patch the vendored trampoline to return errno as Call's r3 on linux/amd64 and linux/arm64, "+
			"where stock purego returns 0 (inline mode)")
	flag.StringVar(&opt.puregoVersion, "purego-version", "", "exact purego version to pin in the emitted go.mod and version gate (default: resolve from -mod)")
	flag.BoolVar(&opt.withWrappers, "with-wrappers", false, "also emit typed call wrappers via ffi-callgen")
	flag.StringVar(&opt.callgenConfig, "callgen-config", "", "ffi-callgen pattern config (with -with-wrappers)")
	flag.BoolVar(&opt.withConformance, "with-conformance-tests", true,
		"emit the tmc/ffi conformance suite into the ejected package, so the copy is "+
			"checked behaviorally rather than only by comparing bytes with upstream")
	flag.BoolVar(&opt.withLoader, "with-loader", false, "also eject the Open/Sym/Close loader (linkname mode; inline mode always emits its own)")
	flag.BoolVar(&opt.withRegister, "with-register", false, "eject registration: stock Register in linkname mode; local ARM64 RegisterFunc in inline mode")
	flag.BoolVar(&opt.withFakecgo, "with-fakecgo", false,
		"also vendor purego's internal/fakecgo into <o>/internal/fakecgo, so inline mode builds under CGO_ENABLED=0 (inline mode; the binary must then contain no other fakecgo)")
	flag.BoolVar(&opt.withCallbacks, "with-callbacks", false,
		"also vendor purego's callback trampoline and emit NewCallback, so C code can call back into "+
			"Go through the ejected package (inline mode; needs runtime/cgo under CGO_ENABLED=1 or "+
			"-with-fakecgo under 0, since the trampoline re-enters Go through crosscall2)")
	flag.IntVar(&opt.maxCallbacks, "max-callbacks", defaultMaxCallbacks,
		"number of entries in the generated callback dispatch table, which bounds how many callbacks "+
			"may be registered (with -with-callbacks)")
	flag.BoolVar(&opt.dryRun, "n", false, "print the file plan without writing anything")
	flag.BoolVar(&opt.verify, "verify", false,
		"check an existing ejected directory against upstream instead of writing: "+
			"report files that differ or are missing and exit non-zero, so a consumer "+
			"can gate CI on the copy staying in sync")
	flag.Parse()

	if err := opt.validate(); err != nil {
		log.Print(err)
		flag.Usage()
		os.Exit(2)
	}
	if err := run(opt); err != nil {
		log.Fatal(err)
	}
}

// options is the parsed command line.
type options struct {
	src             string
	mod             string
	out             string
	pkg             string
	mode            string
	prefix          string
	patchDir        string
	withErrno       bool
	targets         string
	puregoVersion   string
	withWrappers    bool
	callgenConfig   string
	withLoader      bool
	withConformance bool
	withRegister    bool
	withFakecgo     bool
	withCallbacks   bool
	maxCallbacks    int
	dryRun          bool
	verify          bool
}

// flagRule is one illegal flag combination.
//
// The rules are a table rather than a chain of ifs so a test can walk them: each
// carries an options value it rejects and the flags its message must name. A rule
// added to the table is therefore covered by the existing test, which is the
// property the chain did not have — every rejection there needed a hand-written
// test, and the ones that were never written are the ones that regressed.
type flagRule struct {
	// flags are the command-line flags the rule is about. A rejection that does
	// not name them tells the user something is wrong without saying what to
	// change, so the test asserts the message mentions each one.
	flags []string
	why   string
	bad   func(o options) bool

	// example is a minimal options value this rule rejects. The walking test
	// fills in -o and runs validate on it, so the table doubles as the rule's
	// test case and cannot drift from the rule.
	example options
}

var flagRules = []flagRule{{
	// linkname mode defines no global symbols — the trampoline lives in purego —
	// so there is nothing for a prefix to rename.
	flags:   []string{"-prefix", "-mode"},
	why:     "-prefix only applies to -mode=inline",
	bad:     func(o options) bool { return o.prefix != "" && o.mode == "linkname" },
	example: options{mode: "linkname", prefix: "x_"},
}, {
	// Inline mode vendors purego's global symbols into the consumer's binary,
	// where they collide with stock purego unless renamed.
	flags:   []string{"-prefix", "-mode"},
	why:     "-prefix is required with -mode=inline",
	bad:     func(o options) bool { return o.mode == "inline" && o.prefix == "" },
	example: options{mode: "inline"},
}, {
	// Linkname mode ejects no per-platform assembly or dynamic-import files, so
	// there is nothing for a target list to narrow.
	flags:   []string{"-target", "-mode"},
	why:     "-target only applies to -mode=inline",
	bad:     func(o options) bool { return o.targets != "" && o.mode != "inline" },
	example: options{mode: "linkname", targets: "darwin/arm64"},
}, {
	// The patches apply to purego's assembly harness, which only inline mode
	// vendors; linkname mode links against stock purego untouched.
	flags:   []string{"-patch", "-mode"},
	why:     "-patch only applies to -mode=inline",
	bad:     func(o options) bool { return o.patchDir != "" && o.mode != "inline" },
	example: options{mode: "linkname", patchDir: "./p"},
}, {
	// -with-errno is a patch to the vendored trampoline; linkname mode calls
	// stock purego's, which returns 0 in the errno slot on linux.
	flags:   []string{"-with-errno", "-mode"},
	why:     "-with-errno only applies to -mode=inline; linkname mode calls stock purego's trampoline, which it cannot patch",
	bad:     func(o options) bool { return o.withErrno && o.mode != "inline" },
	example: options{mode: "linkname", withErrno: true},
}, {
	// Linkname mode keeps stock purego as a dependency and gets fakecgo from it;
	// a second copy would be a duplicate definition of _cgo_init.
	flags:   []string{"-with-fakecgo", "-mode"},
	why:     "-with-fakecgo only applies to -mode=inline; linkname mode gets fakecgo from stock purego",
	bad:     func(o options) bool { return o.withFakecgo && o.mode != "inline" },
	example: options{mode: "linkname", withFakecgo: true},
}, {
	// Inline mode emits its own dlfcn-backed Open/Sym/Close; copying ffi's
	// purego-free loader on top of it would redeclare all three.
	flags:   []string{"-with-loader", "-mode"},
	why:     "-with-loader only applies to -mode=linkname; inline mode always emits a loader",
	bad:     func(o options) bool { return o.withLoader && o.mode == "inline" },
	example: options{mode: "inline", prefix: "x_", withLoader: true},
}, {
	// The callback path is vendored assembly plus the global symbols that go with
	// it, which is the thing linkname mode exists not to carry: it reaches
	// purego's trampoline by linkname and gets purego.NewCallback for free.
	flags:   []string{"-with-callbacks", "-mode"},
	why:     "-with-callbacks only applies to -mode=inline; linkname mode has purego.NewCallback",
	bad:     func(o options) bool { return o.withCallbacks && o.mode != "inline" },
	example: options{mode: "linkname", withCallbacks: true},
}, {
	// The table is generated at this size and the registry is bounded by it, so
	// a table with no entries is a package whose NewCallback can only panic.
	flags:   []string{"-max-callbacks", "-with-callbacks"},
	why:     "-max-callbacks must be at least 1 with -with-callbacks",
	bad:     func(o options) bool { return o.withCallbacks && o.maxCallbacks < 1 },
	example: options{mode: "inline", prefix: "x_", withCallbacks: true},
}, {
	flags:   []string{"-callgen-config", "-with-wrappers"},
	why:     "-callgen-config requires -with-wrappers",
	bad:     func(o options) bool { return o.callgenConfig != "" && !o.withWrappers },
	example: options{mode: "linkname", callgenConfig: "m.json"},
}, {
	// Both suppress the write, but -n prints what would be written and -verify
	// compares against what is there; running them together says nothing.
	flags:   []string{"-verify", "-n"},
	why:     "-verify and -n are mutually exclusive",
	bad:     func(o options) bool { return o.verify && o.dryRun },
	example: options{mode: "linkname", verify: true, dryRun: true},
}}

func (o *options) validate() error {
	if o.out == "" {
		return fmt.Errorf("-o (output directory) is required")
	}
	switch o.mode {
	case "linkname", "inline":
	default:
		return fmt.Errorf("-mode must be linkname or inline, got %q", o.mode)
	}
	for _, r := range flagRules {
		if r.bad(*o) {
			return errors.New(r.why)
		}
	}
	return nil
}
