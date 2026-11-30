package timeline

import (
	"testing"

	"mediacore/internal/ebml"
)

func TestClockConversions(t *testing.T) {
	c := NewClock(1_000_000)
	if got := c.ToNanos(250); got != 250_000_000 {
		t.Fatalf("ToNanos=%d", got)
	}
	if got := c.FromNanos(250_000_000); got != 250 {
		t.Fatalf("FromNanos=%d", got)
	}
	// Zero scale falls back to the Matroska millisecond default.
	if got := NewClock(0).NanosPerTick; got != 1_000_000 {
		t.Fatalf("default scale=%d", got)
	}
}

func TestNormalizeOrdering(t *testing.T) {
	doc := &ebml.Document{TimecodeScale: 1_000_000, Events: []ebml.BlockEvent{
		{Track: 2, AbsTicks: 10, Nanos: 10_000_000, Sequence: 1, HeaderOff: 9},
		{Track: 1, AbsTicks: 10, Nanos: 10_000_000, Sequence: 1, HeaderOff: 4},
		{Track: 1, AbsTicks: 5, Nanos: 5_000_000, Sequence: 1, HeaderOff: 0},
		{Track: 1, AbsTicks: 10, Nanos: 10_000_000, Sequence: 2, HeaderOff: 7},
	}}
	events, merr := Normalize(doc)
	if merr != nil {
		t.Fatalf("normalize: %v", merr)
	}
	want := []struct {
		track uint64
		seq   int
		nanos int64
	}{
		{1, 1, 5_000_000},
		{1, 1, 10_000_000},
		{1, 2, 10_000_000},
		{2, 1, 10_000_000},
	}
	if len(events) != len(want) {
		t.Fatalf("len=%d", len(events))
	}
	for i, w := range want {
		if events[i].Track != w.track || events[i].Sequence != w.seq || events[i].Nanos != w.nanos {
			t.Fatalf("at %d got track=%d seq=%d nanos=%d want %+v", i,
				events[i].Track, events[i].Sequence, events[i].Nanos, w)
		}
	}
}

func TestFingerprintStability(t *testing.T) {
	a := SumFile([]byte("same-bytes"))
	b := SumFile([]byte("same-bytes"))
	c := SumFile([]byte("other-bytes"))
	if a != b {
		t.Fatal("same input must hash identically")
	}
	if a == c {
		t.Fatal("different input must hash differently")
	}
	if len(a) != 64 {
		t.Fatalf("sha256 hex length=%d", len(a))
	}
}

func finger(file, container, metadata string) Fingerprint {
	return Fingerprint{File: file, Container: container, Metadata: metadata}
}

func TestIndexInvalidationMatrix(t *testing.T) {
	base := finger("f1", "c1", "m1")
	idx := BuildIndex("/x.webm", base, nil, nil)

	if iv := CheckIndex(idx, base); iv != nil {
		t.Fatalf("unchanged material must not invalidate: %+v", iv)
	}
	// Metadata-only edit (same raw bytes framing-wise): index stays reusable.
	if iv := CheckIndex(idx, finger("f1", "c1", "m2")); iv != nil {
		t.Fatalf("metadata change must not invalidate index: %+v", iv)
	}
	// Container change only: index invalidated with the framing reason.
	if iv := CheckIndex(idx, finger("f2", "c2", "m1")); iv == nil || iv.Reason != ReasonContainerChanged {
		t.Fatalf("container change: %+v", iv)
	}
	// Both logical scopes changed: the index reports the framing reason since
	// its offsets are stale; the cache separately reports metadata staleness.
	if iv := CheckIndex(idx, finger("f3", "c3", "m3")); iv == nil || iv.Reason != ReasonContainerChanged {
		t.Fatalf("replacement index reason: %+v", iv)
	}
	// Raw bytes changed but scopes identical: still a replacement for the index.
	if iv := CheckIndex(idx, finger("f9", "c1", "m1")); iv == nil || iv.Reason != ReasonFileReplaced {
		t.Fatalf("byte-only replacement: %+v", iv)
	}
	if iv := CheckIndex(nil, base); iv == nil || iv.Reason != ReasonIndexAbsent {
		t.Fatalf("missing index: %+v", iv)
	}
}

func TestCacheInvalidationMatrix(t *testing.T) {
	c := NewCache()
	base := finger("f1", "c1", "m1")
	c.Put("/x.webm", &CacheEntry{Finger: base, Track: 1, Payload: []byte("pcm")})

	if iv := c.Check("/x.webm", base); iv != nil {
		t.Fatalf("unchanged material should hit: %+v", iv)
	}
	// Metadata-only: cache invalidated, framing index would survive.
	if iv := c.Check("/x.webm", finger("f1", "c1", "m2")); iv == nil || iv.Reason != ReasonMetadataChanged {
		t.Fatalf("metadata-only: %+v", iv)
	}
	// Container-only change: cache stays reusable.
	if iv := c.Check("/x.webm", finger("f2", "c2", "m1")); iv != nil {
		t.Fatalf("container-only change must keep cache reusable: %+v", iv)
	}
	// Both scopes changed: metadata staleness invalidates the cache.
	if iv := c.Check("/x.webm", finger("f3", "c3", "m3")); iv == nil || iv.Reason != ReasonMetadataChanged {
		t.Fatalf("replacement cache reason: %+v", iv)
	}
	if iv := c.Check("/missing.webm", base); iv == nil || iv.Reason != ReasonCacheAbsent {
		t.Fatalf("absent entry: %+v", iv)
	}
}

func TestEvaluateReportsBothScopes(t *testing.T) {
	c := NewCache()
	base := finger("f1", "c1", "m1")
	idx := BuildIndex("/x.webm", base, nil, nil)

	// Wholesale replacement: framing invalidates the index; no cache exists.
	d := Evaluate(c, idx, "/x.webm", finger("f2", "c2", "m2"))
	if d.IndexReason != ReasonContainerChanged {
		t.Fatalf("replacement index decision=%+v", d)
	}
	if d.CacheReason != ReasonCacheAbsent {
		t.Fatalf("replacement cache decision=%+v", d)
	}

	c.Put("/x.webm", &CacheEntry{Finger: base})
	// Metadata update: index reusable, cache invalidated only.
	d = Evaluate(c, idx, "/x.webm", finger("f1", "c1", "m9"))
	if d.IndexReason != "" || d.CacheReason != ReasonMetadataChanged {
		t.Fatalf("metadata decision=%+v", d)
	}
	// Container-only change: index invalidated, cache remains reusable.
	d = Evaluate(c, idx, "/x.webm", finger("f5", "c9", "m1"))
	if d.IndexReason != ReasonContainerChanged || d.CacheReason != "" {
		t.Fatalf("container decision=%+v", d)
	}
}

func TestCacheEntryIsolation(t *testing.T) {
	c := NewCache()
	c.Put("/x", &CacheEntry{Payload: []byte{1, 2, 3}})
	got, ok := c.Get("/x")
	if !ok {
		t.Fatal("expected entry")
	}
	got.Payload[0] = 99
	again, _ := c.Get("/x")
	if again.Payload[0] != 1 {
		t.Fatal("returned payload must be a defensive copy")
	}
}
