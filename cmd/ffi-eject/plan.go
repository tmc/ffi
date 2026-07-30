package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// printPlan writes the dry-run plan to stdout: one line per file, showing what
// ffi-eject would write and where it comes from. Stubbed (empty-content) entries
// are marked so the review can see what is not yet wired.
func printPlan(o options, plan []plannedFile) {
	fmt.Printf("ffi-eject plan (mode=%s, pkg=%s) -> %s\n", o.mode, pkgName(o), o.out)
	for _, f := range plan {
		state := "ready"
		if f.content == "" {
			state = "STUB"
		}
		fmt.Printf("  %-28s  %-18s  [%s]\n", f.name, f.origin, state)
	}
}

// writePlan writes every ready file into o.out, creating the directory. Stubbed
// entries (empty content) are skipped with a warning, so an incomplete build does
// not silently emit empty files.
func writePlan(o options, plan []plannedFile) error {
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return err
	}
	for _, f := range plan {
		if f.content == "" {
			fmt.Fprintf(os.Stderr, "ffi-eject: skipping %s (%s): not yet wired\n", f.name, f.origin)
			continue
		}
		dst := filepath.Join(o.out, f.name)
		if err := os.WriteFile(dst, []byte(f.content), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", dst, err)
		}
		fmt.Printf("wrote %s\n", dst)
	}
	return nil
}

// verifyPlan compares an existing ejected directory against the plan ffi-eject
// would write now, and reports every file whose bytes differ or that is missing.
// It is the byte-identity half of the drift check: the emitted conformance suite
// catches drift that changes behavior, and this catches the rest — a local edit
// that still passes, and files upstream added since the eject.
//
// Files in the directory that the plan does not name are reported but do not fail
// the check. An ejected package is a normal Go package and a consumer may keep
// their own code beside the copy; treating that as drift would make -verify
// unusable for exactly the consumers who gate CI on it.
func verifyPlan(o options, plan []plannedFile) error {
	planned := make(map[string]bool, len(plan))
	var drift []string
	for _, f := range plan {
		if f.content == "" {
			continue // stubbed, same as writePlan
		}
		planned[f.name] = true
		dst := filepath.Join(o.out, f.name)
		got, err := os.ReadFile(dst)
		if errors.Is(err, fs.ErrNotExist) {
			drift = append(drift, fmt.Sprintf("  missing  %s (%s)", f.name, f.origin))
			continue
		}
		if err != nil {
			return err
		}
		if string(got) != f.content {
			drift = append(drift, fmt.Sprintf("  differs  %s (%s)", f.name, f.origin))
		}
	}

	entries, err := os.ReadDir(o.out)
	if err != nil {
		return err
	}
	var extra []string
	for _, e := range entries {
		if e.IsDir() || planned[e.Name()] {
			continue
		}
		if ext := filepath.Ext(e.Name()); ext != ".go" && ext != ".s" {
			continue
		}
		extra = append(extra, e.Name())
	}

	fmt.Printf("ffi-eject -verify (mode=%s, pkg=%s) %s\n", o.mode, pkgName(o), o.out)
	for _, name := range extra {
		fmt.Printf("  extra    %s (not from ffi-eject; not drift)\n", name)
	}
	if len(drift) == 0 {
		fmt.Printf("  %d files match\n", len(planned))
		return nil
	}
	for _, d := range drift {
		fmt.Println(d)
	}
	return fmt.Errorf("%d of %d ejected files drifted from upstream; re-run without -verify to refresh", len(drift), len(planned))
}

func pkgName(o options) string {
	if o.pkg != "" {
		return o.pkg
	}
	return filepath.Base(o.out)
}
