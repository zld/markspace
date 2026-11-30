package safe

import (
	"path/filepath"
	"testing"

	"continuity/internal/fault"
)

func TestJoinAcceptsRelative(t *testing.T) {
	got, err := Join("/tmp/root", "seg/a.mp4")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join("/tmp/root", "seg", "a.mp4")
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestJoinRejectsTraversalAndAbsolute(t *testing.T) {
	bad := []string{"../escape.mp4", "a/../../b.mp4", "/etc/passwd", ".."}
	for _, name := range bad {
		if _, err := Join("/tmp/root", name); err == nil ||
			fault.CodeOf(err) != fault.CodeUntrusted {
			t.Fatalf("expected untrusted_path for %q, got %v", name, err)
		}
	}
	if _, err := Join("/tmp/root", ""); fault.CodeOf(err) != fault.CodeArg {
		t.Fatalf("empty name should be invalid_argument")
	}
}

func TestWithinAndRequire(t *testing.T) {
	ok, err := Within("/tmp/root", "/tmp/root/nested/deep/file.mp4")
	if err != nil || !ok {
		t.Fatalf("nested path should be within: %v", err)
	}
	ok, err = Within("/tmp/root", "/tmp/root2/x")
	if err != nil || ok {
		t.Fatalf("sibling prefix must not match")
	}
	if err := RequireWithin("/tmp/root", "/tmp/root/x"); err != nil {
		t.Fatalf("inside path rejected: %v", err)
	}
	if err := RequireWithin("/tmp/root", "/tmp/other/y"); err == nil ||
		fault.CodeOf(err) != fault.CodeUntrusted {
		t.Fatalf("outside path must be rejected, got %v", err)
	}
}
