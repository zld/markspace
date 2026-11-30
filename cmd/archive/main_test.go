package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runArgs executes the CLI in-process and returns the exit code and captured
// stdout. It is a package-internal test so it can pass plain files.
func runArgs(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := run(args, &out, &errOut)
	return code, out.String() + errOut.String()
}

func TestCLIInterruptResumeMatchesClean(t *testing.T) {
	dir := t.TempDir()
	code, out := runArgs(t, "demo", "--seed", "7", "--budget", "4096",
		"--dir", dir, "--scenario", "faults", "--interrupt-after", "checkpoint")
	if code != 0 {
		t.Fatalf("interrupt exit=%d\n%s", code, out)
	}
	if !strings.Contains(out, "interrupted") {
		t.Fatalf("interrupt output missing notice:\n%s", out)
	}
	code, out = runArgs(t, "resume", "--seed", "7", "--budget", "4096", "--dir", dir, "--scenario", "faults")
	if code != 2 {
		t.Fatalf("resume exit=%d want 2 (corrupt input)\n%s", code, out)
	}
	resumeHash := extractBundleHash(t, out)

	cleanDir := t.TempDir()
	code, out = runArgs(t, "demo", "--seed", "7", "--budget", "4096", "--dir", cleanDir, "--scenario", "faults")
	if code != 2 {
		t.Fatalf("clean exit=%d want 2\n%s", code, out)
	}
	cleanHash := extractBundleHash(t, out)
	if resumeHash != cleanHash {
		t.Fatalf("resume hash %s != clean hash %s", resumeHash, cleanHash)
	}
}

func extractBundleHash(t *testing.T, out string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "bundle sha256: ") {
			return strings.TrimPrefix(line, "bundle sha256: ")
		}
	}
	t.Fatalf("no bundle hash in output:\n%s", out)
	return ""
}

func TestCLIResumeRejectsChangedBudget(t *testing.T) {
	dir := t.TempDir()
	if code, out := runArgs(t, "demo", "--seed", "7", "--budget", "4096", "--dir", dir, "--scenario", "faults"); code != 2 {
		t.Fatalf("demo exit=%d\n%s", code, out)
	}
	code, out := runArgs(t, "resume", "--seed", "7", "--budget", "2048", "--dir", dir, "--scenario", "faults")
	if code != 1 {
		t.Fatalf("changed budget resume exit=%d want 1\n%s", code, out)
	}
	if !strings.Contains(out, "STATE_") {
		t.Fatalf("missing state error in output:\n%s", out)
	}
}

func TestCLIBadArguments(t *testing.T) {
	if code, _ := runArgs(t, "demo", "--seed", "-1"); code != 1 {
		t.Fatalf("negative seed exit=%d", code)
	}
	if code, _ := runArgs(t, "demo", "--budget", "0"); code != 1 {
		t.Fatalf("zero budget exit=%d", code)
	}
	if code, _ := runArgs(t, "demo", "--interrupt-after", "bogus"); code != 1 {
		t.Fatalf("bogus stage exit=%d", code)
	}
	if code, _ := runArgs(t, "bogus"); code != 1 {
		t.Fatalf("bogus command exit=%d", code)
	}
	if code, _ := runArgs(t, "resume", "--interrupt-after", "scan"); code != 1 {
		t.Fatalf("resume interrupt exit=%d", code)
	}
}

func TestCLIDemoWritesManifest(t *testing.T) {
	dir := t.TempDir()
	code, out := runArgs(t, "demo", "--seed", "7", "--budget", "4096", "--dir", dir, "--scenario", "normal")
	if code != 0 {
		t.Fatalf("exit=%d\n%s", code, out)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "seed7-normal", "manifest.json"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("manifest not written: %v %v", matches, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "seed7-normal", "checkpoint.json")); err != nil {
		t.Fatal(err)
	}
}
