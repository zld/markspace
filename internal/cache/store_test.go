package cache

import (
	"bytes"
	"testing"
)

func prov(src string) Provenance {
	return Provenance{SourceID: src, InputDigest: "in-1", Params: "v1"}
}

func TestPutGet(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put("key1", []byte("data"), prov("src-a")); err != nil {
		t.Fatal(err)
	}
	got, ok := s.Get("key1", prov("src-a"))
	if !ok || !bytes.Equal(got, []byte("data")) {
		t.Fatalf("hit expected, got ok=%v data=%q", ok, got)
	}
}

func TestProvenanceConflictRejects(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	if err := s.Put("key1", []byte("data"), prov("src-a")); err != nil {
		t.Fatal(err)
	}
	// Same content key, different source identity: must miss.
	if _, ok := s.Get("key1", prov("src-b")); ok {
		t.Fatal("source conflict must reject the cached entry")
	}
	// Different input digest: must miss.
	if _, ok := s.Get("key1", Provenance{SourceID: "src-a", InputDigest: "in-2", Params: "v1"}); ok {
		t.Fatal("input digest mismatch must reject")
	}
	// Different params: must miss.
	if _, ok := s.Get("key1", Provenance{SourceID: "src-a", InputDigest: "in-1", Params: "v2"}); ok {
		t.Fatal("params mismatch must reject")
	}
}

func TestMissingKeyMisses(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	if _, ok := s.Get("nope", prov("src-a")); ok {
		t.Fatal("unknown key must miss")
	}
}
