package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildMediad compiles the CLI once per test invocation.
func buildMediad(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "mediad")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/mediad")
	cmd.Dir = repoRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build mediad: %v\n%s", err, out)
	}
	return bin
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// cmd/mediad -> repo root is two levels up
	return filepath.Dir(filepath.Dir(wd))
}

func run(t *testing.T, bin string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee := (&exec.ExitError{}); errorsAs(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	return string(out), code
}

func errorsAs(err error, target **exec.ExitError) bool {
	if err == nil {
		return false
	}
	if ee, ok := err.(*exec.ExitError); ok {
		*target = ee
		return true
	}
	return false
}

func TestCLIFixtureAndInspect(t *testing.T) {
	bin := buildMediad(t)
	dir := t.TempDir()
	out, code := run(t, bin, "fixture", "--out", dir)
	if code != 0 || !strings.Contains(out, "samples_per_track=4") {
		t.Fatalf("fixture command failed code=%d out=%s", code, out)
	}
	out, code = run(t, bin, "inspect", "--in", filepath.Join(dir, "good.mov"))
	if code != 0 || !strings.Contains(out, "codec=avc1") ||
		!strings.Contains(out, "source_sha256=") {
		t.Fatalf("inspect failed code=%d out=%s", code, out)
	}
	// truncated inspect exits 2 with stable code and offset
	_, code = run(t, bin, "inspect", "--in", filepath.Join(dir, "truncated.mov"))
	if code != 2 {
		t.Fatalf("truncated inspect exit = %d, want 2", code)
	}
}

func TestCLIRemuxCrashRecoverReuse(t *testing.T) {
	bin := buildMediad(t)
	dir := t.TempDir()
	sampleDir := filepath.Join(dir, "samples")
	outDir := filepath.Join(dir, "out")
	if _, code := run(t, bin, "fixture", "--out", sampleDir); code != 0 {
		t.Fatal("fixture setup failed")
	}
	good := filepath.Join(sampleDir, "good.mov")
	mp := filepath.Join(sampleDir, "map.json")

	// crash run -> 75
	out, code := run(t, bin, "remux", "--in", good, "--map", mp, "--out", outDir,
		"--crash", "after-publish")
	if code != 75 || !strings.Contains(out, "stage=after-publish") {
		t.Fatalf("crash run code=%d out=%s", code, out)
	}
	entries, _ := os.ReadDir(outDir)
	movBefore := countMov(entries)
	if movBefore != 1 {
		t.Fatalf("one published product expected after crash, got %d", movBefore)
	}

	// recover run -> counters exactly matching acceptance
	out, code = run(t, bin, "remux", "--in", good, "--map", mp, "--out", outDir)
	if code != 0 {
		t.Fatalf("recover failed: %s", out)
	}
	for _, want := range []string{
		"recovered=true", "published=0", "tracks=2", "samples=8",
		"time_error_ticks=0", "byte_error=0", "derived_key=", "output_sha256=",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("recovery output missing %q:\n%s", want, out)
		}
	}
	// no second product published
	if entries, _ := os.ReadDir(outDir); countMov(entries) != movBefore {
		t.Fatal("recovery must not publish a second product")
	}

	// reuse run -> reused=true, same digest
	out2, code := run(t, bin, "remux", "--in", good, "--map", mp, "--out", outDir)
	if code != 0 || !strings.Contains(out2, "reused=true") {
		t.Fatalf("reuse run failed: %s", out2)
	}
	if digestOf(out, "output_sha256=") != digestOf(out2, "output_sha256=") {
		t.Fatal("output digest changed on reuse")
	}
}

func TestCLIFailureModesPublishNothing(t *testing.T) {
	bin := buildMediad(t)
	dir := t.TempDir()
	sampleDir := filepath.Join(dir, "samples")
	run(t, bin, "fixture", "--out", sampleDir)

	// bad sample table -> exit 2, no artifacts
	badOut := filepath.Join(dir, "bad1")
	out, code := run(t, bin, "remux", "--in", filepath.Join(sampleDir, "badtable.mov"),
		"--map", filepath.Join(sampleDir, "map.json"), "--out", badOut)
	if code != 2 || !strings.Contains(out, "E_SAMPLE_TABLE") {
		t.Fatalf("bad-table code=%d out=%s", code, out)
	}
	if entries, err := os.ReadDir(badOut); err == nil && len(entries) != 0 {
		t.Fatalf("bad-table run left artifacts: %v", entries)
	}

	// duplicate target mapping -> exit 2, no artifacts
	dupMap := filepath.Join(sampleDir, "dup.json")
	raw, _ := os.ReadFile(filepath.Join(sampleDir, "map.json"))
	dup := strings.Replace(string(raw), `"target_track_id": 102`,
		`"target_track_id": 101`, 1)
	if err := os.WriteFile(dupMap, []byte(dup), 0o644); err != nil {
		t.Fatal(err)
	}
	dupOut := filepath.Join(dir, "bad2")
	out, code = run(t, bin, "remux", "--in", filepath.Join(sampleDir, "good.mov"),
		"--map", dupMap, "--out", dupOut)
	if code != 2 || !strings.Contains(out, "E_DUPLICATE_TARGET") {
		t.Fatalf("duplicate mapping code=%d out=%s", code, out)
	}
	if entries, err := os.ReadDir(dupOut); err == nil && len(entries) != 0 {
		t.Fatalf("duplicate-mapping run left artifacts: %v", entries)
	}
}

func countMov(entries []os.DirEntry) int {
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".mov") {
			n++
		}
	}
	return n
}

func digestOf(out, prefix string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}
