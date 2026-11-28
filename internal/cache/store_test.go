package cache

import (
	"os"
	"path/filepath"
	"testing"

	"archivectl/internal/clock"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(Options{Root: filepath.Join(t.TempDir(), "cache"), Now: func() int64 { return 42 }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPutGetHit(t *testing.T) {
	s := newStore(t)
	key := "k1"
	src := SourceRef{Path: "a.mp4", Hash: "h1", Processor: "v1"}
	if err := s.Put("content", key, Entry{SourcePath: src.Path, SourceHash: src.Hash, Processor: src.Processor}, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	got := s.Get(key, src)
	if !got.Hit() {
		t.Fatalf("expected hit, got %s (%s)", got.Status, got.Reason)
	}
	if string(got.Data) != "payload" {
		t.Fatalf("data=%q", got.Data)
	}
	if got.Entry.CreatedAt != 42 {
		t.Fatalf("created=%d", got.Entry.CreatedAt)
	}
}

func TestSourceMismatchRejected(t *testing.T) {
	s := newStore(t)
	key := "k2"
	if err := s.Put("content", key, Entry{SourcePath: "a.mp4", SourceHash: "h1", Processor: "v1"}, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	got := s.Get(key, SourceRef{Path: "a.mp4", Hash: "h2", Processor: "v1"})
	if got.Status != SourceMismatch {
		t.Fatalf("status=%s", got.Status)
	}
	// Identical content at another path is a legitimate dedupe hit.
	got = s.Get(key, SourceRef{Path: "b.mp4", Hash: "h1", Processor: "v1"})
	if got.Status != Hit {
		t.Fatalf("same-digest path status=%s", got.Status)
	}
}

func TestDigestMismatchRejected(t *testing.T) {
	s := newStore(t)
	key := "k3"
	src := SourceRef{Path: "a.mp4", Hash: "h1", Processor: "v1"}
	if err := s.Put("content", key, Entry{SourcePath: src.Path, SourceHash: src.Hash, Processor: src.Processor}, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	// Corrupt the object behind the cache's back.
	if err := os.WriteFile(s.Path(key), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := s.Get(key, src)
	if got.Status != DigestMismatch {
		t.Fatalf("status=%s", got.Status)
	}
}

func TestProcessorMismatch(t *testing.T) {
	s := newStore(t)
	key := "k4"
	if err := s.Put("content", key, Entry{SourcePath: "a.mp4", SourceHash: "h1", Processor: "v1"}, []byte("p")); err != nil {
		t.Fatal(err)
	}
	got := s.Get(key, SourceRef{Path: "a.mp4", Hash: "h1", Processor: "v2"})
	if got.Status != ProcessorChange {
		t.Fatalf("status=%s", got.Status)
	}
}

func TestMiss(t *testing.T) {
	s := newStore(t)
	if got := s.Get("nope", SourceRef{Processor: "v1"}); got.Status != Miss {
		t.Fatalf("status=%s", got.Status)
	}
}

func TestNamespaceInvalidation(t *testing.T) {
	s := newStore(t)
	src := SourceRef{Path: "a", Hash: "h", Processor: "v1"}
	_ = s.Put("content", "c1", Entry{SourcePath: src.Path, SourceHash: src.Hash, Processor: "v1"}, []byte("1"))
	_ = s.Put("content", "c2", Entry{SourcePath: src.Path, SourceHash: src.Hash, Processor: "v1"}, []byte("2"))
	_ = s.Put("container-index", "k1", Entry{SourcePath: src.Path, SourceHash: src.Hash, Processor: "v1"}, []byte("3"))
	n := s.InvalidateNamespace("content")
	if n != 2 {
		t.Fatalf("invalidated=%d", n)
	}
	if got := s.Get("k1", src); !got.Hit() {
		t.Fatalf("container entry should survive: %s", got.Status)
	}
	if got := s.Get("c1", src); got.Status != Miss {
		t.Fatalf("c1 should be gone: %s", got.Status)
	}
}

func TestEviction(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	now := int64(0)
	s, err := Open(Options{Root: root, MaxBytes: 4096, Now: func() int64 { now++; return now }})
	if err != nil {
		t.Fatal(err)
	}
	src := SourceRef{Path: "a", Hash: "h", Processor: "v1"}
	big := make([]byte, 1024)
	for i := 0; i < 8; i++ {
		key := string(rune('a' + i))
		if err := s.Put("content", key, Entry{SourcePath: src.Path, SourceHash: src.Hash, Processor: "v1"}, big); err != nil {
			t.Fatal(err)
		}
	}
	st := s.Stats()
	if st.Bytes > 4096+1024 {
		t.Fatalf("store not bounded: %d", st.Bytes)
	}
	if st.Evictions == 0 {
		t.Fatal("expected evictions")
	}
}

func TestOpenRequiresRoot(t *testing.T) {
	if _, err := Open(Options{}); clock.CodeOf(err) != clock.CodeInput {
		t.Fatalf("code=%s", clock.CodeOf(err))
	}
}
