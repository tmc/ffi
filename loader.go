// loader.go is the loader tier's typed layer over [Open]/[Sym]/[Close]: a candidate
// search, a handle that reports which candidate won, and options expressed as
// intents rather than as dlopen bits.
//
// The bits do not survive the platform crossing, which is why the options are named
// for what the caller wants instead. Darwin's dlopen(3) says the default scope when
// neither flag is given is RTLD_GLOBAL; glibc's says it is RTLD_LOCAL. Darwin's
// RTLD_GLOBAL is 0x8, which on glibc is RTLD_DEEPBIND. Windows has no mode argument
// at all. There is no portable "unspecified", so this package names a default and
// documents it rather than inheriting whatever the platform would have done.

//go:build (amd64 || arm64) && (darwin || freebsd || linux || netbsd || windows)

package ffi

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// A Library is an open shared library. Use [Load] to obtain one.
//
// The zero value is not usable.
type Library struct {
	handle uintptr
	path   string
	info   os.FileInfo

	// process marks the pseudo-library returned by [Process], which owns no handle
	// of its own and must not be closed.
	process bool
}

// A LoadOption is an intent, honored as closely as each platform allows. Options
// that a platform cannot express are advisory there and are documented as such;
// none of them fail a load.
type LoadOption func(*loadConfig)

type loadConfig struct {
	lazy      bool
	private   bool
	transient bool
	raw       int
}

// Now binds every symbol when the library is loaded, so a missing one fails at
// [Load] rather than at the first call through it. This is the default.
//
// It is advisory on 32-bit Android, where purego computes RTLD_NOW as zero, and on
// Windows, which has no equivalent.
func Now() LoadOption { return func(c *loadConfig) { c.lazy = false } }

// Lazy defers symbol binding to first use.
func Lazy() LoadOption { return func(c *loadConfig) { c.lazy = true } }

// Private keeps the library's symbols out of the process-wide lookup scope, so they
// cannot satisfy or shadow a later binding elsewhere.
//
// It is named Private rather than Local because it is not uniformly a flag: on
// Linux, FreeBSD, NetBSD and Android, RTLD_LOCAL is zero, so "private" is the
// absence of RTLD_GLOBAL rather than a bit of its own. It is advisory on Windows.
func Private() LoadOption { return func(c *loadConfig) { c.private = true } }

// Transient permits the library to be unmapped by [Library.Close].
//
// The default is the opposite: a loaded library stays resident for the life of the
// process, because every address [Library.Sym] returned is a bare function pointer
// that unmapping turns into a dangling one, with nothing to catch a later call
// through it. Residency is also what the other platforms do anyway — dlclose is a
// no-op on musl, and glibc declines to unload a library with pending thread-local
// destructors — so the default makes the one platform that can dangle behave like
// the ones that cannot.
//
// Use it for short-lived probe loads, typically a test harness that compiles a
// fresh library per case and would otherwise hold every one of them. On most
// platforms it is advisory: it asks for unloading, it does not guarantee it.
func Transient() LoadOption { return func(c *loadConfig) { c.transient = true } }

// Raw ORs platform-specific dlopen bits into the mode. It is unportable by
// construction — the same numeric value means different things on different
// systems — and exists so that a caller needing a flag this package has not named
// is not worse off than calling dlopen directly. Prefer the named options.
//
// It is ignored on Windows, which takes no mode.
func Raw(mode int) LoadOption { return func(c *loadConfig) { c.raw |= mode } }

// A Skipped records a symbol [Library.Syms] could not resolve. The error is kept
// because dlsym's failure text distinguishes a missing symbol from a wrong image,
// and that distinction is what makes a postmortem tractable.
type Skipped struct {
	Name string
	Err  error
}

// A CandidateError records a failed candidate attempt in [Load].
// Path is the candidate as passed by the caller; Resolved is the path after
// symlink resolution, or Path if symlink resolution did not apply.
type CandidateError struct {
	Path     string
	Resolved string
	Err      error
}

func (e *CandidateError) Error() string {
	return fmt.Sprintf("%s: %v", e.Path, e.Err)
}

func (e *CandidateError) Unwrap() error {
	return e.Err
}

// registry holds every library opened by Load, so that two candidates naming the
// same file — a symlink, a second prefix, a linked worktree — yield one handle
// rather than two images. Duplicate images of one library split whatever process-
// wide state it owns, and the crash surfaces far from the load.
//
// Identity is os.SameFile, not string equality: dlopen already returns the same
// handle for a repeated path (Darwin's man page says so explicitly), so the only
// hazard left is distinct paths reaching one file, and the documented remedy for a
// duplicate is to symlink them.
var registry struct {
	sync.Mutex
	libs []*Library
}

// Load opens the first of candidates that loads, and reports which one that was.
//
// It takes a list because the dynamic loader will not search for one: Darwin's
// dlopen(3) states plainly that "In general, dyld does not search for dylibs" and
// that "There are no configuration files to control dlopen searching". Deciding
// what belongs on the list — an environment override, a build variant, a download
// cache — is the caller's policy; trying them in order and saying which won is
// this package's job.
//
// The default is eager binding in the process-wide scope, kept resident for the
// life of the process: see [Now], [Private] and [Transient].
//
// There is deliberately no Loaded or IsResident query. The obvious implementation
// is dlopen with RTLD_NOLOAD, and that handle is reference-counted on both Darwin
// and glibc — so a residency check would take a reference on every call and keep
// alive a library its caller had already closed. A query that changes what it
// measures is worse than no query.
func Load(candidates []string, opts ...LoadOption) (*Library, error) {
	if len(candidates) == 0 {
		return nil, errors.New("ffi: Load: no candidates")
	}
	var cfg loadConfig
	for _, opt := range opts {
		opt(&cfg)
	}

	registry.Lock()
	defer registry.Unlock()

	var errs []error
	for _, path := range candidates {
		resolved, info, err := identify(path)
		if err != nil {
			errs = append(errs, &CandidateError{Path: path, Resolved: resolved, Err: err})
			continue
		}
		if lib := findLoaded(info); lib != nil {
			return lib, nil
		}
		handle, err := openLibrary(resolved, cfg)
		if err != nil {
			errs = append(errs, &CandidateError{Path: path, Resolved: resolved, Err: err})
			continue
		}
		lib := &Library{handle: handle, path: resolved, info: info}
		registry.libs = append(registry.libs, lib)
		return lib, nil
	}
	return nil, fmt.Errorf("ffi: Load: no candidate loaded: %w", errors.Join(errs...))
}

// processScope is the pseudo-library [Process] returns. It is a package-level value
// rather than a fresh one per call so that == compares as callers expect, and it is
// not in the registry: there is nothing to deduplicate and nothing to close.
var processScope = &Library{process: true}

// Process returns a pseudo-library that resolves symbols against every image loaded
// into the process, in load order, rather than against one library.
//
// It answers the case [Load] cannot: a symbol that lives in a library some other
// component loads, later, by a path this caller does not know. Binding it through a
// path would mean either loading a second image of that library or guessing where
// the first one came from. The process scope is the honest way to say "whoever
// provides this, by the time I ask".
//
// The cost is that the lookup is unscoped: it will happily resolve a same-named
// symbol from an unrelated image, and it cannot report which one it came from. Use
// [Load] whenever the providing library is known.
//
// It cannot be closed, and [Library.Path] is empty because there is no one file. On
// Windows there is no process-wide symbol scope at all and [Library.Sym] reports
// that rather than guessing; see loader_windows.go.
func Process() *Library { return processScope }

// identify resolves path through any symlinks and stats it, so that two candidates
// naming one file compare equal.
func identify(path string) (string, os.FileInfo, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		// Not every loadable name is a filesystem path: a bare "libc.so.6" or a
		// Windows DLL name is resolved by the loader's own search. Hand it through
		// unresolved; such a load cannot participate in same-file detection.
		return path, nil, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return resolved, nil, err
	}
	return resolved, info, nil
}

// findLoaded returns the already-open library backed by info, if any. registry must
// be held. A nil info means the candidate is not a stattable path, so it cannot be
// matched and is always opened afresh; dlopen still dedupes it by name.
func findLoaded(info os.FileInfo) *Library {
	if info == nil {
		return nil
	}
	for _, lib := range registry.libs {
		if lib.info != nil && os.SameFile(lib.info, info) {
			return lib
		}
	}
	return nil
}

// Path returns the candidate that loaded, with symlinks resolved. It belongs in any
// report about the library: which of several candidates won is the first thing a
// version-skew or wrong-variant bug needs answered.
func (l *Library) Path() string { return l.path }

// Handle returns the underlying loader handle, for [Sym] and for code that predates
// this type.
//
// For [Process] it returns the platform's pseudo-handle, which is not a pointer and
// is legitimately zero on Linux — so a zero from Handle is not evidence of failure
// there. On Windows there is no such pseudo-handle and it returns zero meaninglessly;
// prefer [Library.Sym], which reports the difference.
func (l *Library) Handle() uintptr {
	if l.process {
		return processHandle
	}
	return l.handle
}

// Sym returns the address of the named symbol, suitable as the fn argument to
// [Call]. It fails on a missing symbol; use [Library.Syms] to bind a set and
// inspect what was missing afterwards.
func (l *Library) Sym(name string) (uintptr, error) {
	if l.process {
		return symProcess(name)
	}
	return Sym(l.handle, name)
}

// Syms resolves names, returning the addresses it found and a [Skipped] for each it
// did not. It never fails as a whole.
//
// It exists so that a partial bind is inspectable rather than silent. Tolerating
// version skew by skipping absent symbols is reasonable; doing it invisibly is not,
// because the first call through a symbol that was never bound looks exactly like a
// bug in the calling code. Callers should assert on the returned slice at their own
// boundary.
func (l *Library) Syms(names []string) (map[string]uintptr, []Skipped) {
	found := make(map[string]uintptr, len(names))
	var skipped []Skipped
	for _, name := range names {
		addr, err := l.Sym(name)
		if err != nil {
			skipped = append(skipped, Skipped{Name: name, Err: err})
			continue
		}
		found[name] = addr
	}
	return found, skipped
}

// Close releases the library and forgets it, so a later [Load] of the same file
// opens it again.
//
// Unless the library was loaded with [Transient], the platform has been asked to
// keep it mapped, so addresses already returned by [Library.Sym] remain callable.
// With [Transient] they do not: the mapping may be gone, a stale address is still
// non-zero, and a call through one crashes with no Go-level diagnostic.
// It is an error to close [Process]: the pseudo-library owns no reference, and
// dlclose of a pseudo-handle is not a defined operation.
func (l *Library) Close() error {
	if l.process {
		return errors.New("ffi: Close: the process scope is not a library and cannot be closed")
	}
	registry.Lock()
	for i, lib := range registry.libs {
		if lib == l {
			registry.libs = append(registry.libs[:i], registry.libs[i+1:]...)
			break
		}
	}
	registry.Unlock()
	return Close(l.handle)
}
