package main

import (
	"bytes"
	"embed"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// patchSuffix is the extension that marks a file in -patch as a patch for the
// upstream source of the same name: sys_amd64.s.patch patches sys_amd64.s.
const patchSuffix = ".patch"

// patchSet is the contents of a -patch directory: unified diffs to apply to
// purego's assembly harness before it is sliced, prefixed, and written out.
//
// Inline mode vendors purego's trampoline rather than linking against it, which
// makes local changes to that assembly possible — a fix that has not landed
// upstream yet, or a change that never will because it is specific to this
// bridge. Keeping those as patches against pristine upstream, rather than as an
// edited copy checked into the consumer's tree, is what preserves the property
// the whole tool is built on: re-running ffi-eject against a newer purego either
// reproduces the change or fails loudly because the patch no longer applies.
//
// Patches apply to the upstream file as read from the module cache, before
// SliceTrampoline and before symbol prefixing, so they are written against the
// purego source a reader can diff them with — not against ffi-eject's output.
//
// -with-errno contributes patches of its own, shipped in errnopatch and applied
// before the -patch directory's. The two compose: a -patch hunk for the same file
// applies on top of the errno change, and fails, like any other stale patch, only
// if its context overlaps the lines the errno change touches.
type patchSet struct {
	dir   string
	files map[string]string // upstream basename -> patch text
	used  map[string]bool
	errno map[string]string // upstream basename -> -with-errno patch text
}

// errnoPatches teach the syscallX trampoline to read errno on linux, where
// upstream stores 0 in the errno slot. After the C call returns, on the same
// thread, the trampoline calls __errno_location and stores the 32-bit int it
// points at. Only the linux branch changes; every other GOOS assembles exactly as
// upstream.
//
//go:embed errnopatch/*.patch
var errnoPatches embed.FS

// loadPatches reads dir and, with withErrno, the -with-errno patches. It returns
// an empty set when there is nothing to apply. Every entry in dir must end in
// .patch; anything else is a file the caller believes is doing something and that
// would silently do nothing.
func loadPatches(dir string, withErrno bool) (*patchSet, error) {
	ps := &patchSet{dir: dir, files: map[string]string{}, used: map[string]bool{}, errno: map[string]string{}}
	if dir == "" && !withErrno {
		return ps, nil
	}
	// Checked once, up front: a missing patch(1) is a property of the machine, not
	// of any one patch, and reporting it here beats failing partway through a plan.
	if _, err := exec.LookPath("patch"); err != nil {
		return nil, fmt.Errorf("-patch and -with-errno require the patch(1) command: %w", err)
	}
	if withErrno {
		entries, err := errnoPatches.ReadDir("errnopatch")
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			body, err := errnoPatches.ReadFile(path.Join("errnopatch", e.Name()))
			if err != nil {
				return nil, err
			}
			ps.errno[strings.TrimSuffix(e.Name(), patchSuffix)] = string(body)
		}
	}
	if dir == "" {
		return ps, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read -patch dir: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, patchSuffix) {
			return nil, fmt.Errorf("%s: not a %s file; -patch takes one <upstream-name>%s per patched file",
				filepath.Join(dir, name), patchSuffix, patchSuffix)
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		ps.files[strings.TrimSuffix(name, patchSuffix)] = string(body)
	}
	return ps, nil
}

// apply returns src with the patches for the named upstream file applied, the
// -with-errno one first, and reports whether there were any. A patch that fails to
// apply is an error: the usual cause is a purego bump that moved the code out from
// under it, which is exactly the moment a human has to look at the assembly again.
func (ps *patchSet) apply(name, src string) (string, bool, error) {
	errno, withErrno := ps.errno[name]
	patch, withPatch := ps.files[name]
	if withErrno {
		out, err := applyPatch(name, src, errno, "-with-errno's "+path.Join("errnopatch", name+patchSuffix))
		if err != nil {
			return "", false, err
		}
		src = out
	}
	if withPatch {
		ps.used[name] = true
		out, err := applyPatch(name, src, patch, filepath.Join(ps.dir, name+patchSuffix))
		if err != nil {
			if withErrno {
				err = fmt.Errorf("%w\n%s%s applies on top of -with-errno's change to the same file and must not overlap it",
					err, name, patchSuffix)
			}
			return "", false, err
		}
		src = out
	}
	return src, withErrno || withPatch, nil
}

// applyPatch returns src with patch applied; what names the patch in errors.
//
// The work happens through patch(1) rather than a hand-rolled applier: it is the
// tool the patches are authored and tested against, it accepts every diff dialect
// a contributor will produce, and its reject output says more about a failure
// than a bespoke parser would. ffi-eject already requires the go command, so
// depending on a second standard tool is not a new kind of dependency.
//
// -F 0 forbids fuzz. patch(1) will otherwise slide a hunk past non-matching
// context and report success, which for assembly means a change that lands in the
// wrong place, still assembles, and misbehaves at run time.
func applyPatch(name, src, patch, what string) (string, error) {
	// Everything runs in a scratch directory so that a failed apply leaves its
	// .rej and .orig files there rather than in the consumer's output.
	dir, err := os.MkdirTemp("", "ffi-eject-patch-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)

	var (
		in     = filepath.Join(dir, name)
		out    = filepath.Join(dir, name+".patched")
		pfile  = filepath.Join(dir, name+patchSuffix)
		reject = filepath.Join(dir, name+".rej")
	)
	if err := os.WriteFile(in, []byte(src), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(pfile, []byte(patch), 0o644); err != nil {
		return "", err
	}

	cmd := exec.Command("patch", "-u", "-F", "0", "-s", "-i", pfile, "-r", reject, "-o", out, in)
	cmd.Dir = dir
	if stdout, err := cmd.CombinedOutput(); err != nil {
		// patch(1) reports where it saved the rejects, but that path is inside the
		// scratch directory this function removes on the way out. The rejected
		// hunks themselves are worth keeping; a path to a deleted file is not.
		msg := bytes.TrimSpace(truncLines(stdout, "saving rejects to"))
		if rej, rerr := os.ReadFile(reject); rerr == nil && len(bytes.TrimSpace(rej)) > 0 {
			msg = append(msg, "\nrejected hunks:\n"...)
			msg = append(msg, bytes.TrimSpace(rej)...)
		}
		return "", fmt.Errorf("apply %s to %s: %w\n%s", what, name, err, msg)
	}

	patched, err := os.ReadFile(out)
	if err != nil {
		return "", fmt.Errorf("read patched %s: %w", name, err)
	}
	return string(patched), nil
}

// truncLines cuts every line of b at the first occurrence of sub, keeping what
// came before it. Trailing punctuation left dangling by the cut goes too.
func truncLines(b []byte, sub string) []byte {
	lines := bytes.Split(b, []byte("\n"))
	for i, ln := range lines {
		if j := bytes.Index(ln, []byte(sub)); j >= 0 {
			lines[i] = bytes.TrimRight(ln[:j], "-, ")
		}
	}
	return bytes.Join(lines, []byte("\n"))
}

// unused reports patches that named a file this eject never vendored. It is a
// hard error rather than a warning: a patch that silently applies to nothing
// looks like a change that shipped and is not one, and the likeliest cause is a
// typo in the name or a file that left the plan.
func (ps *patchSet) unused() error {
	var stale []string
	for name := range ps.files {
		if !ps.used[name] {
			stale = append(stale, name+patchSuffix)
		}
	}
	if len(stale) == 0 {
		return nil
	}
	slices.Sort(stale)
	return fmt.Errorf("%s: %s applied to nothing; no vendored file has that name",
		ps.dir, strings.Join(stale, ", "))
}

// prunedOutput reports patches whose file was applied and then dropped from the
// plan by -target. Without this the patch would be read, applied, and discarded in
// silence, which reads exactly like a change that shipped — the same failure
// unused guards against, arriving by a different route.
//
// Every vendored artifact is written as vendor_<upstream name>, so the mapping
// from a patch back to its output file needs no table.
func (ps *patchSet) prunedOutput(plan []plannedFile) error {
	kept := make(map[string]bool, len(plan))
	for _, f := range plan {
		kept[f.name] = true
	}
	var dropped []string
	for name := range ps.used {
		if !kept["vendor_"+name] {
			dropped = append(dropped, name+patchSuffix)
		}
	}
	if len(dropped) == 0 {
		return nil
	}
	slices.Sort(dropped)
	return fmt.Errorf("%s: %s patched a file that -target excluded from the eject; drop the patch or widen -target",
		ps.dir, strings.Join(dropped, ", "))
}

// readmeSection describes the applied patches in the emitted README, so someone
// reading an ejected package can tell that its vendored assembly is not stock
// purego without diffing it against upstream. It returns the empty string when
// nothing was patched.
func (ps *patchSet) readmeSection() string {
	var b strings.Builder
	if len(ps.errno) > 0 {
		b.WriteString("\n## errno on linux\n\n" +
			"Built with -with-errno: the vendored syscallX trampoline is NOT stock purego.\n" +
			"On linux/amd64 and linux/arm64 it calls __errno_location after the C call, on\n" +
			"the same thread, and returns the 32-bit errno as Call's r3; stock purego\n" +
			"returns 0 there. darwin already captures errno and is unchanged. Re-run\n" +
			"ffi-eject with -with-errno to reproduce this package, including with -verify.\n")
	}

	var applied []string
	for name := range ps.used {
		applied = append(applied, name)
	}
	if len(applied) == 0 {
		return b.String()
	}
	slices.Sort(applied)

	b.WriteString("\n## Local patches\n\nThe vendored assembly is NOT stock purego. These files were patched from\n")
	b.WriteString(ps.dir + " before slicing and symbol prefixing:\n\n")
	for _, name := range applied {
		b.WriteString("  - " + name + " (" + name + patchSuffix + ")\n")
	}
	b.WriteString("\nRe-run ffi-eject with the same -patch directory to reproduce this package,\n" +
		"including with -verify. Patches apply with zero fuzz, so a purego bump that\n" +
		"moves the patched code fails the eject rather than silently dropping the change.\n")
	return b.String()
}

// originPrefix marks a plan entry whose source was patched, so the dry-run plan
// and -verify output distinguish a vendored file from a vendored-and-modified one.
func originPrefix(patched bool) string {
	if patched {
		return "patch+"
	}
	return ""
}

// note returns the provenance line for a patched file, so the ejected copy says on
// its face that it is not stock purego.
func (ps *patchSet) note(name string) string {
	var by []string
	if _, ok := ps.errno[name]; ok {
		by = append(by, "-with-errno")
	}
	if _, ok := ps.files[name]; ok {
		by = append(by, name+patchSuffix)
	}
	return "Patched with " + strings.Join(by, " and ") + " before slicing; not stock upstream."
}
