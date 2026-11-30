package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestSaveLoadUsable(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	blob := []byte("stage-output")
	cp := StageCheckpoint{
		Stage: "parse", Version: 1, Seq: 0,
		InputSHA256: "in", OutputSHA256: sha(blob),
	}
	if err := s.Save(cp, blob); err != nil {
		t.Fatal(err)
	}
	got, gotBlob, err := s.Load("parse")
	if err != nil {
		t.Fatal(err)
	}
	if got.InputSHA256 != "in" || string(gotBlob) != "stage-output" {
		t.Fatalf("round trip failed: %+v %q", got, gotBlob)
	}
	if !Usable(got, "in", 1) {
		t.Fatal("checkpoint must be usable with matching input and version")
	}
	if Usable(got, "other", 1) || Usable(got, "in", 2) {
		t.Fatal("checkpoint must reject changed input digest or version")
	}
}

func TestLoadAbsent(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	cp, blob, err := s.Load("nope")
	if err != nil || cp != nil || blob != nil {
		t.Fatalf("absent stage must load as nil: %v %+v", err, cp)
	}
}

func TestClear(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	blob := []byte("x")
	_ = s.Save(StageCheckpoint{Stage: "a", Version: 1, OutputSHA256: sha(blob)}, blob)
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	cp, _, err := s.Load("a")
	if err != nil || cp != nil {
		t.Fatal("clear must remove checkpoints")
	}
}
