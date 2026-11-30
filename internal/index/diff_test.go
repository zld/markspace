package index

import (
	"testing"

	"github.com/zld/rtx/internal/container"
	"github.com/zld/rtx/internal/fixture"
)

func currentDigest(t *testing.T, o fixture.Opts) *container.Digest {
	t.Helper()
	a, d, _ := digestOf(t, o)
	_ = a
	return d
}

func verifiedEntry(d *container.Digest, params string) Entry {
	return Entry{Content: d.Content, Container: d.Container, ParamsKey: params,
		Status: StatusVerified, Dir: "out", TrackTiming: d.TrackTiming, TrackLayout: d.TrackLayout}
}

func TestDecideTimingChangeUnderSamePackaging(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	o := fixture.Opts{Timescale: 90000, Durations: []uint32{3000, 3000, 3000}}
	d1 := currentDigest(t, o)
	_ = s.Upsert(verifiedEntry(d1, "p"))

	o.Durations = []uint32{3000, 4500, 3000}
	d2 := currentDigest(t, o)
	dec := Decide(s, d2, "p", nil)
	if dec.Action != ActionRecompute {
		t.Fatalf("timing change must recompute, got %s", dec.Action)
	}
	if d1.Content == d2.Content {
		t.Fatal("timing change should alter content digest")
	}
}

func TestDecideRemuxReportsLayoutNotTiming(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	o := fixture.Opts{Durations: []uint32{3000, 3000}, FastStart: false}
	d1 := currentDigest(t, o)
	_ = s.Upsert(verifiedEntry(d1, "p"))

	o.FastStart = true
	d2 := currentDigest(t, o)
	dec := Decide(s, d2, "p", nil)
	if dec.Action != ActionReuse || !dec.LayoutOnly {
		t.Fatalf("pure remux should reuse after re-parse: %+v", dec)
	}
	if len(dec.TrackChanges) != 1 || !dec.TrackChanges[0].LayoutChanged || dec.TrackChanges[0].TimingChanged {
		t.Fatalf("expected layout-only change: %+v", dec.TrackChanges)
	}
}

func TestDecideEmptyContentNeverMatches(t *testing.T) {
	s, _ := Open(t.TempDir())
	d := &container.Digest{Content: "", Container: "x", TrackTiming: map[uint32]string{}, TrackLayout: map[uint32]string{}}
	if dec := Decide(s, d, "", nil); dec.Action != ActionRecompute {
		t.Fatalf("empty keys must not reuse, got %s", dec.Action)
	}
}

func TestKeyDependsOnBothParts(t *testing.T) {
	a := Key("content", "params")
	if a == Key("content2", "params") || a == Key("content", "params2") {
		t.Fatal("key must depend on content and params")
	}
	if a != Key("content", "params") {
		t.Fatal("key must be stable")
	}
}
