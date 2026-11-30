package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"mediasync/internal/scenario"
)

// decodeDemo reads the single JSON object from out.
func decodeDemo(t *testing.T, path string) map[string]interface{} {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return m
}

func TestCLIDemoHelp(t *testing.T) {
	if code := run([]string{"help"}); code != 0 {
		t.Fatalf("help exit=%d", code)
	}
	if code := run(nil); code != 2 {
		t.Fatalf("no-arg exit=%d", code)
	}
}

func TestCLIDemoRequiresOut(t *testing.T) {
	if code := run([]string{"demo", "--seed", "7"}); code != 2 {
		t.Fatalf("missing --out should exit 2, got %d", code)
	}
}

func TestCLIUnknownSample(t *testing.T) {
	if code := run([]string{"sample", "--out", t.TempDir(), "--scenario", "bogus"}); code != 2 {
		t.Fatalf("unknown scenario should exit 2, got %d", code)
	}
}

func TestCLISampleFailureExitsNonZero(t *testing.T) {
	dir := t.TempDir()
	// A corrupt or overlapping sample must fail observably: the process
	// exits non-zero even though the JSON carries the located diagnostics.
	if code := run([]string{"sample", "--out", dir, "--scenario", "overlap"}); code == 0 {
		t.Fatalf("overlap sample should exit non-zero")
	}
	b, err := os.ReadFile(filepath.Join(dir, "subs-en.srt"))
	if err != nil {
		t.Fatalf("overlap sample did not write its source: %v", err)
	}
	if len(b) == 0 {
		t.Fatalf("empty source")
	}
}

func TestCLISampleSuccess(t *testing.T) {
	if code := run([]string{"sample", "--out", t.TempDir(), "--scenario", "loss"}); code != 0 {
		t.Fatalf("loss sample exit=%d", code)
	}
}

func TestCLIDemoResumeMatchesDigest(t *testing.T) {
	dir := t.TempDir()
	if code := run([]string{"demo", "--seed", "7", "--out", dir, "--indent"}); code != 0 {
		t.Fatalf("demo exit=%d", code)
	}
	// Capture the manifest digest written by the clean alignment.
	manifestPath := filepath.Join(dir, "align", "manifest.json")
	first, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"demo", "--seed", "7", "--out", dir, "--resume"}); code != 0 {
		t.Fatalf("resume exit=%d", code)
	}
	second, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("manifest changed on resume")
	}
}

// TestCLIDemoP95 exercises the 20-second-equivalent sample 30 times and
// asserts the 95th percentile stays under the acceptance budget.
func TestCLIDemoP95(t *testing.T) {
	if testing.Short() {
		t.Skip("timing check skipped in -short mode")
	}
	dir := t.TempDir()
	res, err := scenario.Demo(scenario.Options{Seed: 7, OutDir: dir, Iterations: 30})
	if err != nil {
		t.Fatalf("timed demo: %v", err)
	}
	if res.P95Ms > 250 {
		t.Fatalf("p95_ms=%.3f exceeds 250", res.P95Ms)
	}
	if res.ManifestSHA256 == "" {
		t.Fatalf("no digest")
	}
}
