package main

import (
	"fmt"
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

func pkgName(o options) string {
	if o.pkg != "" {
		return o.pkg
	}
	return filepath.Base(o.out)
}
