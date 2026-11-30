package fault

import (
	"errors"
	"testing"
)

func TestNewAndErrorString(t *testing.T) {
	e := New(CodeTruncated, "sample %d cut short", 7)
	if e.Code != CodeTruncated || e.Message != "sample 7 cut short" {
		t.Fatalf("unexpected error: %+v", e)
	}
	if e.Offset != -1 {
		t.Fatalf("default offset should be -1, got %d", e.Offset)
	}
	if s := e.Error(); s != "truncated_sample: sample 7 cut short" {
		t.Fatalf("unexpected string %q", s)
	}
	located := At(e, "/tmp/a.mp4", 2, 4096)
	if located.Path != "/tmp/a.mp4" || located.Track != 2 || located.Offset != 4096 {
		t.Fatalf("location not applied: %+v", located)
	}
	if s := located.Error(); !contains(s, "/tmp/a.mp4") || !contains(s, "track=2") || !contains(s, "offset=4096") {
		t.Fatalf("located string missing fields: %q", s)
	}
}

func TestAtPreservesExistingLocation(t *testing.T) {
	orig := New(CodeZeroDuration, "first")
	orig.Path = "/keep.mp4"
	orig.Offset = 10
	got := At(orig, "/other.mp4", 3, 99)
	if got.Path != "/keep.mp4" || got.Offset != 10 || got.Track != 3 {
		t.Fatalf("existing location overwritten: %+v", got)
	}
}

func TestAtWrapsPlainError(t *testing.T) {
	got := WithPath(errors.New("disk on fire"), "/x.mov")
	if got.Code != CodeIO || got.Path != "/x.mov" || got.Message != "disk on fire" {
		t.Fatalf("wrap failed: %+v", got)
	}
	if CodeOf(errors.New("plain")) != CodeIO {
		t.Fatal("CodeOf fallback wrong")
	}
	if CodeOf(New(CodeLimit, "x")) != CodeLimit {
		t.Fatal("CodeOf should read code")
	}
}

func TestAtNil(t *testing.T) {
	if At(nil, "p", 1, 1) != nil {
		t.Fatal("nil error must pass through as nil")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
