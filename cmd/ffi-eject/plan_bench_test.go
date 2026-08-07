package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// BenchmarkPlan measures how long it takes to assemble the file plan for each
// eject configuration, without writing anything.
//
// The interesting cost is not Go's — it is the subprocesses. Target pruning runs
// go list over the assembled plan once per selected GOOS/GOARCH with CGO_ENABLED
// both on and off, so a change that adds a go list call per file rather than per
// target does not fail any test; it makes the tool quietly unusable on a wide
// -target list. The subbenchmarks are what make that visible: compare inline
// against inline_target and the pruning cost is the difference, attributable
// rather than buried in a single number.
//
// ReportMetric carries the plan's file count so a regression in bytes-per-file
// can be told apart from one in files-per-eject.
func BenchmarkPlan(b *testing.B) {
	if testing.Short() {
		b.Skip("downloads purego and plans repeatedly")
	}

	repo := repoRoot(b)
	mod := benchModule(b)
	host := runtime.GOOS + "/" + runtime.GOARCH

	base := options{
		src:           repo,
		mod:           mod,
		out:           filepath.Join(mod, "internal", "ffi"),
		pkg:           "ffi",
		puregoVersion: patchTestPuregoVersion,
	}
	linkname := func(f func(*options)) options {
		o := base
		o.mode = "linkname"
		f(&o)
		return o
	}
	inline := func(f func(*options)) options {
		o := base
		o.mode = "inline"
		o.prefix = "bmk_"
		f(&o)
		return o
	}

	cases := []struct {
		name string
		o    options
	}{
		{"linkname", linkname(func(o *options) {})},
		{"linkname_conformance", linkname(func(o *options) { o.withConformance = true })},
		{"linkname_wrappers", linkname(func(o *options) { o.withWrappers = true })},
		{"inline", inline(func(o *options) {})},
		{"inline_target_host", inline(func(o *options) { o.targets = host })},
		{"inline_fakecgo", inline(func(o *options) { o.withFakecgo = true; o.targets = host })},
		{"inline_conformance", inline(func(o *options) { o.withConformance = true })},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			plan, err := planFor(tc.o)
			if err != nil {
				b.Fatalf("plan: %v", err)
			}
			var bytes int
			for _, f := range plan {
				bytes += len(f.content)
			}

			b.ResetTimer()
			for b.Loop() {
				if _, err := planFor(tc.o); err != nil {
					b.Fatal(err)
				}
			}
			// After the loop: ResetTimer clears custom metrics, so reporting the
			// plan's size before it silently drops both numbers.
			b.ReportMetric(float64(len(plan)), "files")
			b.ReportMetric(float64(bytes), "bytes")
		})
	}
}

// planFor dispatches on mode the way run does, minus the write.
func planFor(o options) ([]plannedFile, error) {
	if o.mode == "inline" {
		return planInline(o)
	}
	return planLinkname(o)
}

// benchModule is newPatchModule for a benchmark: one throwaway module with purego
// downloaded, shared by every subbenchmark so the download is not measured.
func benchModule(b *testing.B) string {
	b.Helper()
	dir := b.TempDir()
	writeFile(b, filepath.Join(dir, "go.mod"),
		"module example.com/planbench\n\ngo 1.23\n\nrequire github.com/ebitengine/purego "+patchTestPuregoVersion+"\n")
	dl := exec.Command("go", "mod", "download", puregoPath)
	dl.Dir = dir
	if out, err := dl.CombinedOutput(); err != nil {
		b.Fatalf("go mod download: %v\n%s", err, out)
	}
	return dir
}
