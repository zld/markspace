package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openStore(t *testing.T, dir, task string) *Store {
	t.Helper()
	s, err := Open(dir, task)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPublishReuseAndDeterminism(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir, "task-1")
	e1, act, err := s.Publish("bitstream", []byte("payload-one"))
	if err != nil || act != ActionPublished {
		t.Fatalf("publish: %v %v", act, err)
	}
	e2, act, err := s.Publish("bitstream", []byte("payload-one"))
	if err != nil || act != ActionReused || e2.SHA256 != e1.SHA256 {
		t.Fatalf("reuse: %v %v", act, err)
	}
	if st := s.Stats(); st.Published != 1 || st.Reused != 1 {
		t.Fatalf("stats = %+v", st)
	}
	if _, _, err := s.Publish("bitstream", []byte("different")); !errors.Is(err, ErrPublishConflict) {
		t.Fatalf("conflict not detected: %v", err)
	}
	man1 := s.Manifest()
	if _, _, err := s.Publish("audio", []byte("pcm")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(man1), "bitstream") {
		t.Fatalf("manifest missing stage: %s", man1)
	}
}

func TestJournalDedupAcrossRuns(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 3; i++ {
		s := openStore(t, dir, "task-1")
		if _, _, err := s.Publish("bitstream", []byte("payload-one")); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if _, _, err := s.Publish("audio", []byte("pcm")); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if got := len(s.Recorded()); got != 2 {
			t.Fatalf("run %d recorded %d entries, want 2", i, got)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, JournalFileName))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), `"stage"`); n != 2 {
		t.Fatalf("journal has %d entries, want deduplicated 2:\n%s", n, data)
	}
}

func TestCrashAfterArtifactThenAdopt(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir, "task-1")
	s.SetCrashAtPublish(2)
	if _, _, err := s.Publish("stage-a", []byte("aaa")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Publish("stage-b", []byte("bbb")); !errors.Is(err, ErrCrash) {
		t.Fatalf("expected injected crash, got %v", err)
	}
	// On disk: an artifact with no journal entry.
	if _, err := os.Stat(filepath.Join(dir, "artifacts", "stage-b.bin")); err != nil {
		t.Fatalf("artifact missing after crash: %v", err)
	}
	jdata, _ := os.ReadFile(filepath.Join(dir, JournalFileName))
	if strings.Contains(string(jdata), `"stage-b"`) {
		t.Fatal("journal must not record the crashed stage")
	}

	// Rerun: must adopt, not republish.
	s2 := openStore(t, dir, "task-1")
	if rep := s2.ValidateArtifacts(); rep.HasErrors() {
		t.Fatalf("recorded artifact failed validation: %+v", rep.Faults)
	}
	_, act, err := s2.Publish("stage-b", []byte("bbb"))
	if err != nil || act != ActionAdopted {
		t.Fatalf("expected adoption, got %v %v", act, err)
	}
	if st := s2.Stats(); st.Duplicates != 0 || st.Unrecorded != 0 {
		t.Fatalf("recovery counters = %+v", st)
	}
	s3 := openStore(t, dir, "task-1")
	if _, act, err := s3.Publish("stage-b", []byte("bbb")); err != nil || act != ActionReused {
		t.Fatalf("second rerun: %v %v", act, err)
	}
}

func TestCorruptJournalStops(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir, "task-1")
	if _, _, err := s.Publish("bitstream", []byte("payload")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, JournalFileName)
	data, _ := os.ReadFile(path)
	// Tamper with the recorded hash but leave it valid JSON.
	tampered := strings.Replace(string(data), `"size": 7`, `"size": 8`, 1)
	if tampered == string(data) {
		t.Fatalf("test did not tamper with the journal:\n%s", data)
	}
	if err := os.WriteFile(path, []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}
	s2, _ := Open(dir, "task-1")
	err := s2.Load()
	if !errors.Is(err, ErrCorruptJournal) {
		t.Fatalf("tampered journal not detected: %v", err)
	}

	// Structurally invalid JSON is also corrupt.
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	s3, _ := Open(dir, "task-1")
	if err := s3.Load(); !errors.Is(err, ErrCorruptJournal) {
		t.Fatalf("invalid JSON not detected: %v", err)
	}
}

func TestValidateArtifactsDetectsMismatch(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir, "task-1")
	e, _, err := s.Publish("audio", []byte("pcm-data"))
	if err != nil {
		t.Fatal(err)
	}
	if rep := s.ValidateArtifacts(); rep.HasErrors() {
		t.Fatalf("clean store failed validation: %+v", rep.Faults)
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(e.Artifact)), []byte("pcm-data-changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep := s.ValidateArtifacts()
	if !rep.HasErrors() {
		t.Fatal("modified artifact not detected")
	}
	found := false
	for _, f := range rep.Faults {
		if strings.Contains(f.Detail, "audio") {
			found = true
		}
	}
	if !found {
		t.Fatalf("mismatch not attributed to its stage: %+v", rep.Faults)
	}
}

func TestOpenRejectsBadInput(t *testing.T) {
	if _, err := Open("", "t"); err == nil {
		t.Fatal("empty dir must fail")
	}
	if _, err := Open(t.TempDir(), ""); err == nil {
		t.Fatal("empty task must fail")
	}
	s := openStore(t, t.TempDir(), "t")
	if _, _, err := s.Publish("../escape", []byte("x")); err == nil {
		t.Fatal("path traversal in stage key must fail")
	}
	if _, _, err := s.Publish("", []byte("x")); err == nil {
		t.Fatal("empty stage must fail")
	}
}

func TestManifestDeterministic(t *testing.T) {
	dir := t.TempDir()
	build := func() string {
		s := openStore(t, dir, "task-9")
		for _, st := range []string{"c", "a", "b"} {
			if _, _, err := s.Publish(st, []byte("content-"+st)); err != nil {
				t.Fatal(err)
			}
		}
		return string(s.Manifest())
	}
	first := build()
	for i := 0; i < 3; i++ {
		s := openStore(t, dir, "task-9")
		if got := string(s.Manifest()); got != first {
			t.Fatalf("manifest differs between runs:\n%s\n%s", first, got)
		}
	}
}
