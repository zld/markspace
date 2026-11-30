package cache

import (
	"os"
	"path/filepath"
	"testing"

	"mediasync/internal/mserr"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPutGetHit(t *testing.T) {
	s := newStore(t)
	data := []byte("segment manifest v1")
	src := "segments:v1"
	if _, err := s.Put(src, "manifest", data); err != nil {
		t.Fatal(err)
	}
	got, res, err := s.Get(src)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Hit || res.Polluted {
		t.Fatalf("res=%+v", res)
	}
	if string(got) != string(data) {
		t.Fatalf("data=%q", got)
	}
	if res.Meta.MediaType != "manifest" || res.Meta.Size != int64(len(data)) {
		t.Fatalf("meta=%+v", res.Meta)
	}
}

func TestGetMiss(t *testing.T) {
	s := newStore(t)
	_, res, err := s.Get("absent")
	if err != nil {
		t.Fatal(err)
	}
	if res.Hit || res.Polluted {
		t.Fatalf("res=%+v", res)
	}
}

func TestDigestMismatchTreatedAsPollution(t *testing.T) {
	s := newStore(t)
	src := "segments:v1"
	if _, err := s.Put(src, "manifest", []byte("original")); err != nil {
		t.Fatal(err)
	}
	// Corrupt the object in place.
	k, _ := key(src)
	if err := os.WriteFile(s.objectPath(k), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, res, err := s.Get(src)
	if !res.Polluted || res.Hit {
		t.Fatalf("res=%+v", res)
	}
	if !mserr.HasCode(err, mserr.DigestMismatch) {
		t.Fatalf("expected DigestMismatch, got %v", err)
	}
	// The polluted entry must be removed, so a subsequent get is a clean
	// miss rather than a repeated failure.
	_, res2, err2 := s.Get(src)
	if err2 != nil || res2.Hit || res2.Polluted {
		t.Fatalf("after purge: res=%+v err=%v", res2, err2)
	}
}

func TestSourceMismatchTreatedAsPollution(t *testing.T) {
	s := newStore(t)
	src := "segments:v1"
	if _, err := s.Put(src, "manifest", []byte("x")); err != nil {
		t.Fatal(err)
	}
	// Rewrite the metadata to claim a different source, simulating a
	// key collision or a hand-edited cache.
	k, _ := key(src)
	meta := `{"source":"other","digest":"deadbeef","size":1,"media_type":"m"}`
	if err := os.WriteFile(s.metaPath(k), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	_, res, err := s.Get(src)
	if !res.Polluted {
		t.Fatalf("res=%+v", res)
	}
	if !mserr.HasCode(err, mserr.CacheCorrupt) {
		t.Fatalf("expected CacheCorrupt, got %v", err)
	}
}

func TestRecomputeAfterPollution(t *testing.T) {
	s := newStore(t)
	src := "segments:v1"
	s.Put(src, "manifest", []byte("v1"))
	k, _ := key(src)
	os.WriteFile(s.objectPath(k), []byte("corrupt"), 0o644)
	_, res, _ := s.Get(src)
	if !res.Polluted {
		t.Fatalf("expected pollution")
	}
	// Caller recomputes and repopulates.
	if _, err := s.Put(src, "manifest", []byte("v1-recomputed")); err != nil {
		t.Fatal(err)
	}
	got, res2, err := s.Get(src)
	if err != nil || !res2.Hit {
		t.Fatalf("res=%+v err=%v", res2, err)
	}
	if string(got) != "v1-recomputed" {
		t.Fatalf("got %q", got)
	}
}

func TestMissingObjectWithMetaIsPollution(t *testing.T) {
	s := newStore(t)
	src := "x"
	s.Put(src, "m", []byte("data"))
	k, _ := key(src)
	os.Remove(s.objectPath(k))
	_, res, _ := s.Get(src)
	if !res.Polluted {
		t.Fatalf("expected pollution for missing object")
	}
}

func TestOpenRejectsEmpty(t *testing.T) {
	if _, err := Open(""); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected OutOfBounds, got %v", err)
	}
}

func TestKeyRejectsEmptySource(t *testing.T) {
	if _, err := key("  "); !mserr.HasCode(err, mserr.InvalidRange) {
		t.Fatalf("expected InvalidRange, got %v", err)
	}
}

func TestVerify(t *testing.T) {
	s := newStore(t)
	src := "a"
	s.Put(src, "m", []byte("payload"))
	meta, hit, err := s.Verify(src)
	if err != nil || !hit || meta.Size != 7 {
		t.Fatalf("meta=%+v hit=%v err=%v", meta, hit, err)
	}
	if _, _, err := s.Verify("absent"); err != nil {
		t.Fatalf("verify missing should not error: %v", err)
	}
}

func TestCacheFilesAreNamedBySourceHash(t *testing.T) {
	s := newStore(t)
	src := "job-42"
	s.Put(src, "m", []byte("y"))
	k, _ := key(src)
	if _, err := os.Stat(filepath.Join(s.dir, k+".bin")); err != nil {
		t.Fatalf("object not at hashed path: %v", err)
	}
}
