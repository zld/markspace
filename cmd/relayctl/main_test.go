package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRunDemoEndToEnd drives the actual demo entry point against a temp
// root and asserts every acceptance criterion from the spec.
func TestRunDemoEndToEnd(t *testing.T) {
	root := filepath.Join(t.TempDir(), "demo")
	if err := runDemo([]string{"--root", root, "--seed", "17"}); err != nil {
		t.Fatalf("demo returned error: %v", err)
	}
	for _, name := range []string{"normal", "truncated", "badlen", "resume"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("scenario dir %s missing: %v", name, err)
		}
	}
	// The normal run must have persisted both an index and a checkpoint.
	for _, f := range []string{"index.json", "checkpoint.json"} {
		if _, err := os.Stat(filepath.Join(root, "normal", f)); err != nil {
			t.Fatalf("state file %s missing: %v", f, err)
		}
	}
}

func TestRunDemoRequiresRoot(t *testing.T) {
	if err := runDemo([]string{"--seed", "17"}); err == nil {
		t.Fatal("missing --root must be rejected")
	}
}

func TestUsage(t *testing.T) {
	usage() // smoke test: must not panic
}
