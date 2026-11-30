package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildBinary compiles the command once per test run so exit codes are
// observed on a real process, not on an in-process call.
func buildBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "medialab")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = "."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

type result struct {
	stdout string
	stderr string
	code   int
}

func runCLI(t *testing.T, bin string, args ...string) result {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run %v: %v", args, err)
		}
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

func output(t *testing.T, r result) string { return r.stdout + r.stderr }

func TestAcceptanceFlow(t *testing.T) {
	if testing.Short() {
		t.Skip("acceptance test builds the binary")
	}
	bin := buildBinary(t)
	dir := t.TempDir()
	media := filepath.Join(dir, "media")

	r := runCLI(t, bin, "fixture", "--dir", media)
	if r.code != 0 {
		t.Fatalf("fixture exit %d\n%s", r.code, output(t, r))
	}
	for _, name := range []string{"audio.mp4", "video.mp4", "v1.json", "corrupt.json"} {
		if _, err := os.Stat(filepath.Join(media, name)); err != nil {
			t.Fatalf("fixture %s missing: %v", name, err)
		}
	}

	r = runCLI(t, bin, "verify",
		"--manifest", filepath.Join(media, "v1.json"),
		"--quality", "0.95", "--max-bitrate", "12000000", "--budget-ms", "300000")
	if r.code != 0 {
		t.Fatalf("verify exit %d\n%s", r.code, output(t, r))
	}
	for _, want := range []string{
		"roundtrip_rate=1.000",
		"keyframe_hit_rate=1.000",
		"segment_hash_match=1",
		"constraint name=quality_floor",
		"constraint name=max_bitrate bound=12000000 source=cli",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("verify output missing %q:\n%s", want, r.stdout)
		}
	}
	if !strings.Contains(r.stdout, "source=") {
		t.Errorf("verify output missing constraint sources:\n%s", r.stdout)
	}

	r = runCLI(t, bin, "verify", "--manifest", filepath.Join(media, "corrupt.json"), "--expect-error")
	if r.code != 2 {
		t.Fatalf("corrupt verify exit %d, want 2\n%s", r.code, output(t, r))
	}
	if !strings.Contains(output(t, r), "offset=") {
		t.Errorf("corruption not located by offset:\n%s", output(t, r))
	}

	r = runCLI(t, bin, "migrate",
		"--manifest", filepath.Join(media, "v1.json"),
		"--to", "v2", "--fail-at", "commit", "--verify-rollback")
	if r.code != 0 {
		t.Fatalf("migrate exit %d\n%s", r.code, output(t, r))
	}
	if !strings.Contains(r.stdout, "rollback_hash_match=1") {
		t.Errorf("rollback not proven:\n%s", r.stdout)
	}

	// A normal migration must produce v2 and be byte-identical on a rerun.
	out := filepath.Join(media, "out.v2.json")
	r = runCLI(t, bin, "migrate", "--manifest", filepath.Join(media, "v1.json"), "--to", "v2", "--output", out)
	if r.code != 0 {
		t.Fatalf("migrate exit %d\n%s", r.code, output(t, r))
	}
	first, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	r = runCLI(t, bin, "migrate", "--manifest", filepath.Join(media, "v1.json"), "--to", "v2", "--output", out)
	if r.code != 0 {
		t.Fatalf("second migrate exit %d\n%s", r.code, output(t, r))
	}
	second, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatal("repeated migration produced different bytes")
	}
	if !strings.Contains(string(first), `"version": "v2"`) {
		t.Fatalf("output is not v2:\n%s", first)
	}
}

func TestVerifyUnexpectedCorruptionExitsTwo(t *testing.T) {
	if testing.Short() {
		t.Skip("acceptance test builds the binary")
	}
	bin := buildBinary(t)
	dir := t.TempDir()
	media := filepath.Join(dir, "media")
	if r := runCLI(t, bin, "fixture", "--dir", media); r.code != 0 {
		t.Fatalf("fixture exit %d\n%s", r.code, output(t, r))
	}
	r := runCLI(t, bin, "verify", "--manifest", filepath.Join(media, "corrupt.json"))
	if r.code != 2 {
		t.Fatalf("exit %d, want 2\n%s", r.code, output(t, r))
	}
}
