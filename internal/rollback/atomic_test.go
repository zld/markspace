package rollback

import (
	"os"
	"path/filepath"
	"testing"

	"media-check/internal/fault"
)

func files(v string) map[string][]byte {
	return map[string][]byte{
		"manifest.json": []byte(`{"version":2,"codec":"h264","tag":"` + v + `"}`),
		"segments.bin":  []byte("segment-bytes-" + v),
	}
}

func TestPublishAndRecover(t *testing.T) {
	root := t.TempDir()
	if err := Publish(root, "v1", files("v1"), false); err != nil {
		t.Fatal(err)
	}
	active, err := Active(root)
	if err != nil || active != "v1" {
		t.Fatalf("active=%q err=%v", active, err)
	}
	if err := Publish(root, "v2", files("v2"), false); err != nil {
		t.Fatal(err)
	}
	active, _ = Active(root)
	if active != "v2" {
		t.Fatalf("active=%q", active)
	}
	rel, err := Inspect(filepath.Join(root, "v2"))
	if err != nil {
		t.Fatal(err)
	}
	if !rel.Complete || !rel.Verified {
		t.Fatalf("rel=%s", rel.Summary())
	}
}

func TestPublishBeforeInterrupt(t *testing.T) {
	root := t.TempDir()
	if err := Publish(root, "v1", files("v1"), false); err != nil {
		t.Fatal(err)
	}
	err := Publish(root, "v2", files("v2"), true)
	if !fault.IsInterrupted(err) {
		t.Fatalf("err=%v", err)
	}
	// Pointer still names v1, and v1 is intact.
	active, _ := Active(root)
	if active != "v1" {
		t.Fatalf("active=%q", active)
	}
	old, err := Inspect(filepath.Join(root, "v1"))
	if err != nil || !old.Complete || !old.Verified {
		t.Fatalf("old release damaged: %v %v", old, err)
	}
	// v2 is complete on disk but not active.
	newer, err := Inspect(filepath.Join(root, "v2"))
	if err != nil || !newer.Complete || !newer.Verified {
		t.Fatalf("new release not complete: %v %v", newer, err)
	}
	// Recovery keeps the old release active.
	got, err := Recover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != "v1" {
		t.Fatalf("recovered to %q, want v1", got)
	}
	if active, _ := Active(root); active != "v1" {
		t.Fatalf("pointer moved to %q", active)
	}
	// There is exactly one active version: the pointer.
	entries, _ := os.ReadDir(root)
	pointers := 0
	for _, e := range entries {
		if e.Name() == PointerFile {
			pointers++
		}
	}
	if pointers != 1 {
		t.Fatalf("found %d pointers", pointers)
	}
}

func TestRecoverNoPointerActivatesNewest(t *testing.T) {
	root := t.TempDir()
	if err := Publish(root, "v1", files("v1"), false); err != nil {
		t.Fatal(err)
	}
	if err := Publish(root, "v3", files("v3"), true); err != nil && !fault.IsInterrupted(err) {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(root, PointerFile))
	got, err := Recover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got != "v3" {
		t.Fatalf("recovered to %q, want v3", got)
	}
}

func TestIncompleteReleaseNotActivated(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "v9"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "v9", "manifest.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := Switch(root, "v9")
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodePublishState {
		t.Fatalf("err=%v", err)
	}
	if _, err := Recover(root); err != nil {
		// No complete releases at all is a distinct, acceptable failure.
		fe, _ := fault.From(err)
		if fe == nil || fe.Code != fault.CodeRollbackState {
			t.Fatalf("unexpected recover err=%v", err)
		}
	}
}

func TestMixedStateDetected(t *testing.T) {
	root := t.TempDir()
	if err := Publish(root, "v1", files("v1"), false); err != nil {
		t.Fatal(err)
	}
	// Corrupt the active release after publication.
	if err := os.WriteFile(filepath.Join(root, "v1", "segments.bin"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Recover(root)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeRollbackMixed {
		t.Fatalf("err=%v", err)
	}
}

func TestVerificationMismatchDetected(t *testing.T) {
	root := t.TempDir()
	if err := Publish(root, "v1", files("v1"), false); err != nil {
		t.Fatal(err)
	}
	// Swap a file but keep the verification record: the record no longer
	// matches and the release must be reported unverified.
	os.WriteFile(filepath.Join(root, "v1", "manifest.json"), []byte(`{"evil":true}`), 0o644)
	rel, err := Inspect(filepath.Join(root, "v1"))
	if err != nil {
		t.Fatal(err)
	}
	if rel.Verified {
		t.Fatal("tampered release still verified")
	}
}

func TestRollbackSwitchesBack(t *testing.T) {
	root := t.TempDir()
	if err := Publish(root, "v1", files("v1"), false); err != nil {
		t.Fatal(err)
	}
	if err := Publish(root, "v2", files("v2"), false); err != nil {
		t.Fatal(err)
	}
	if err := Rollback(root, "v1"); err != nil {
		t.Fatal(err)
	}
	active, _ := Active(root)
	if active != "v1" {
		t.Fatalf("active=%q", active)
	}
	// Both releases still exist in full.
	list, err := List(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("releases=%v", list)
	}
	for _, r := range list {
		if !r.Complete || !r.Verified {
			t.Fatalf("release damaged: %s", r.Summary())
		}
	}
}

func TestInvalidVersionRejected(t *testing.T) {
	root := t.TempDir()
	err := Publish(root, "../evil", files("x"), false)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodePublishState {
		t.Fatalf("err=%v", err)
	}
}

func TestActiveMissing(t *testing.T) {
	root := t.TempDir()
	v, err := Active(root)
	if err != nil || v != "" {
		t.Fatalf("v=%q err=%v", v, err)
	}
}
