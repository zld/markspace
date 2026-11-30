package main

import (
	"os"
	"path/filepath"
	"testing"

	"avcheck/internal/fixture"
)

// TestEndToEnd drives the three commands the way the acceptance record does.
func TestEndToEnd(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input")
	result := filepath.Join(dir, "result")

	if code := run([]string{"generate", "--out", input}); code != exitOK {
		t.Fatalf("generate exit = %d", code)
	}
	if code := run([]string{"process", "--in", input, "--out", result}); code != exitPartial {
		t.Fatalf("process exit = %d, want %d", code, exitPartial)
	}
	if code := run([]string{"verify", "--in", input, "--out", result}); code != exitPartial {
		t.Fatalf("verify exit = %d, want %d", code, exitPartial)
	}
	for _, f := range []string{
		filepath.Join(result, "normal", "manifest.json"),
		filepath.Join(result, "corrupt", "manifest.json"),
		filepath.Join(result, "verify.json"),
	} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("missing output %s: %v", f, err)
		}
	}

	// A second process run must reproduce byte-identical manifests.
	again := filepath.Join(dir, "again")
	if code := run([]string{"process", "--in", input, "--out", again}); code != exitPartial {
		t.Fatalf("second process exit = %d", code)
	}
	for _, rel := range []string{"normal/manifest.json", "corrupt/manifest.json"} {
		a, err := os.ReadFile(filepath.Join(result, rel))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(again, rel))
		if err != nil {
			t.Fatal(err)
		}
		if string(a) != string(b) {
			t.Fatalf("%s differs across runs", rel)
		}
	}
}

// TestProcessNormalGroupExitsZero checks the healthy group alone is a
// clean success.
func TestProcessNormalGroupExitsZero(t *testing.T) {
	dir := t.TempDir()
	normal := filepath.Join(dir, "normal")
	spec := fixture.Spec{
		Name:          "only",
		FragmentCount: 2,
		Tracks: []fixture.Track{
			{ID: 1, Timescale: 90000, Handler: "vide", Width: 320, Height: 180,
				Color:          &fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1},
				SampleDuration: 3000, SampleSize: 80, SyncEvery: 1, SamplesPerFragment: 2},
		},
	}
	if _, err := fixture.GenerateFile(normal, spec); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if code := run([]string{"process", "--in", normal, "--out", out}); code != exitOK {
		t.Fatalf("process exit = %d", code)
	}
}

func TestArgumentErrors(t *testing.T) {
	if code := run(nil); code != exitError {
		t.Fatalf("no args exit = %d", code)
	}
	if code := run([]string{"bogus"}); code != exitError {
		t.Fatalf("bad command exit = %d", code)
	}
	if code := run([]string{"process"}); code != exitError {
		t.Fatalf("missing flags exit = %d", code)
	}
	if code := run([]string{"process", "--in", "/nonexistent", "--out", t.TempDir()}); code != exitError {
		t.Fatalf("missing input dir exit = %d", code)
	}
}
