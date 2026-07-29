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
//
//   - inline: additionally eject purego's syscallX trampoline asm + dlfcn loader
//     with symbol prefixing, so the consumer has NO purego dependency at all.
//     Requires -prefix; incompatible with -with-register. Darwin-proven; the
//     emitted linux/freebsd/netbsd loaders are for build coverage and their
//     coexistence is not yet proven. Higher maintenance than linkname.
//
// Usage:
//
//	ffi-eject -src <tmc/ffi dir> -o ./internal/ffi [-pkg ffi] [-mode linkname]
//	          [-prefix mlxffi_] [-with-wrappers -callgen-config m.json]
//	          [-with-register] [-purego-version <ver>] [-n]
package main

import (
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
	flag.StringVar(&opt.puregoVersion, "purego-version", "", "exact purego version to pin in the emitted go.mod (default: resolve from -mod)")
	flag.BoolVar(&opt.withWrappers, "with-wrappers", false, "also emit typed call wrappers via ffi-callgen")
	flag.StringVar(&opt.callgenConfig, "callgen-config", "", "ffi-callgen pattern config (with -with-wrappers)")
	flag.BoolVar(&opt.withRegister, "with-register", false, "also eject the reflection tier (forces a stock purego dependency; not zero-dep)")
	flag.BoolVar(&opt.dryRun, "n", false, "print the file plan without writing anything")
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
	src           string
	mod           string
	out           string
	pkg           string
	mode          string
	prefix        string
	puregoVersion string
	withWrappers  bool
	callgenConfig string
	withRegister  bool
	dryRun        bool
}

func (o *options) validate() error {
	if o.out == "" {
		return fmt.Errorf("-o (output directory) is required")
	}
	switch o.mode {
	case "linkname", "inline":
	default:
		return fmt.Errorf("-mode must be linkname or inline, got %q", o.mode)
	}
	if o.prefix != "" && o.mode == "linkname" {
		// linkname mode does not define any global symbols (the trampoline lives
		// in purego), so there is nothing to prefix.
		return fmt.Errorf("-prefix only applies to -mode=inline")
	}
	if o.mode == "inline" && o.prefix == "" {
		return fmt.Errorf("-prefix is required with -mode=inline")
	}
	if o.mode == "inline" && o.withRegister {
		return fmt.Errorf("-with-register is incompatible with -mode=inline zero-dep output")
	}
	if o.callgenConfig != "" && !o.withWrappers {
		return fmt.Errorf("-callgen-config requires -with-wrappers")
	}
	return nil
}
