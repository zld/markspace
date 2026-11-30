package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"continuity/internal/fault"
)

func TestStageCommitAndVerify(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tmp, sum, size, err := s.Stage("clip.mp4", strings.NewReader("media-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(tmp, tempSuffix) {
		t.Fatalf("staged path must be a temp file: %s", tmp)
	}
	// Before commit, nothing is public.
	if ok, _ := s.Published("clip.mp4", ""); ok {
		t.Fatal("staged file must not be visible as published")
	}
	pub, err := s.Commit(tmp, "clip.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Published("clip.mp4", sum); err != nil || !ok {
		t.Fatalf("committed output must verify: ok=%v err=%v", ok, err)
	}
	if size != int64(len("media-bytes")) {
		t.Fatalf("size mismatch %d", size)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("staging temp must be gone after commit")
	}
	if !strings.Contains(pub, PublicDir) {
		t.Fatalf("output landed outside public dir: %s", pub)
	}
}

func TestResumeDiscardsLeftoverTemp(t *testing.T) {
	root := t.TempDir()
	s, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.Stage("a.mp4", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.Stage("b.mp4", strings.NewReader("y")); err != nil {
		t.Fatal(err)
	}
	n, err := s.Resume()
	if err != nil || n != 2 {
		t.Fatalf("resume must discard 2 temps, got %d err=%v", n, err)
	}
	entries, _ := os.ReadDir(filepath.Join(root, StagingDir))
	if len(entries) != 0 {
		t.Fatal("staging must be empty after resume")
	}
	// Idempotent.
	n, _ = s.Resume()
	if n != 0 {
		t.Fatal("second resume should find nothing")
	}
}

func TestDigestMismatchDetected(t *testing.T) {
	s, _ := New(t.TempDir())
	tmp, _, _, _ := s.Stage("c.mp4", strings.NewReader("original"))
	pub, _ := s.Commit(tmp, "c.mp4")
	if err := os.WriteFile(pub, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err := s.Published("c.mp4", "0000000000")
	if err != nil || ok {
		t.Fatalf("digest mismatch must fail verification: ok=%v err=%v", ok, err)
	}
}

func TestUntrustedNamesRejected(t *testing.T) {
	s, _ := New(t.TempDir())
	if _, err := s.StagingPath("../escape.mp4"); err == nil ||
		fault.CodeOf(err) != fault.CodeUntrusted {
		t.Fatalf("traversal in staging must be rejected, got %v", err)
	}
	if _, err := s.PublicPath("/etc/passwd"); err == nil ||
		fault.CodeOf(err) != fault.CodeUntrusted {
		t.Fatalf("absolute public path must be rejected, got %v", err)
	}
}

func TestCommitMissingStagingFails(t *testing.T) {
	s, _ := New(t.TempDir())
	missing, _ := s.StagingPath("ghost.mp4")
	if _, err := s.Commit(missing, "ghost.mp4"); err == nil {
		t.Fatal("committing a non-existent temp must fail")
	}
}
