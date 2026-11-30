package archive

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadFilesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	mp, rp, err := WriteFixtureFiles(dir, 7, ScenarioFaults, false)
	if err != nil {
		t.Fatal(err)
	}
	f, err := LoadFiles(mp, rp)
	if err != nil {
		t.Fatal(err)
	}
	want := ScenarioFiles(7, ScenarioFaults)
	if !bytes.Equal(f.Media, want.Media) || !bytes.Equal(f.RTP, want.RTP) {
		t.Fatal("loaded bytes differ from generated fixture")
	}
	// Refuse to clobber without overwrite.
	if _, _, err := WriteFixtureFiles(dir, 7, ScenarioFaults, false); !errors.Is(err, ErrBadInput) {
		t.Fatalf("expected ErrBadInput, got %v", err)
	}
	if _, _, err := WriteFixtureFiles(dir, 7, ScenarioFaults, true); err != nil {
		t.Fatal(err)
	}
}

func TestLoadFilesRejects(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadFiles("", ""); !errors.Is(err, ErrBadInput) {
		t.Fatalf("empty path: %v", err)
	}
	dirPath := filepath.Join(dir, "sub")
	if err := os.Mkdir(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFiles(dirPath, dirPath); !errors.Is(err, ErrBadInput) {
		t.Fatalf("directory path: %v", err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFiles(empty, empty); err == nil {
		t.Fatal("empty file accepted")
	}
}
