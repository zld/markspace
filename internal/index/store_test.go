package index

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/zld/rtx/internal/container"
	"github.com/zld/rtx/internal/fixture"
)

func digestOf(t *testing.T, o fixture.Opts) (*container.Asset, *container.Digest, []byte) {
	t.Helper()
	raw, err := fixture.Render(o)
	if err != nil {
		t.Fatal(err)
	}
	a, err := container.Read(bytes.NewReader(raw), int64(len(raw)), container.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	d, err := container.Compute(a, raw)
	if err != nil {
		t.Fatal(err)
	}
	return a, d, raw
}

func TestStoreSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := Entry{
		Content: "abc", Container: "pkg", ParamsKey: "params",
		Dir: "out/abc", Status: StatusVerified,
		TrackTiming: map[uint32]string{1: "t1"},
		TrackLayout: map[uint32]string{1: "l1"},
	}
	if err := s.Upsert(e); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := s2.Find("abc", "params")
	if got == nil {
		t.Fatal("entry not persisted")
	}
	if got.Dir != "out/abc" || got.UpdatedAt == "" {
		t.Fatalf("bad entry %+v", got)
	}
}

func TestStoreRejectsUnverified(t *testing.T) {
	s, _ := Open(t.TempDir())
	if err := s.Upsert(Entry{Content: "c", ParamsKey: "p", Status: "partial"}); err == nil {
		t.Fatal("must refuse non-verified entry")
	}
}

func TestStoreCorrupt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("expected corrupt index error")
	}
}

func TestArtifactsIntact(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	rel := "out/x"
	if err := os.MkdirAll(filepath.Join(dir, rel), 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("hello")
	p := filepath.Join(dir, rel, "manifest.json")
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	e := &Entry{Dir: rel, Artifacts: []Artifact{{Name: "manifest.json", Bytes: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}}}
	if !s.ArtifactsIntact(e) {
		t.Fatal("expected intact")
	}
	if err := os.WriteFile(p, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s.ArtifactsIntact(e) {
		t.Fatal("tampered artifact must not be intact")
	}
}

func TestDecideNoEntry(t *testing.T) {
	s, _ := Open(t.TempDir())
	_, d, _ := digestOf(t, fixture.Opts{Durations: []uint32{1000}})
	dec := Decide(s, d, "p", nil)
	if dec.Action != ActionRecompute {
		t.Fatalf("want recompute, got %s", dec.Action)
	}
}

func TestDecideSameContentReuse(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	a, d, raw := digestOf(t, fixture.Opts{Durations: []uint32{1000, 2000}, FastStart: true})
	if err := s.Upsert(Entry{Content: d.Content, Container: d.Container, ParamsKey: "p",
		Status: StatusVerified, Dir: "out", TrackTiming: d.TrackTiming, TrackLayout: d.TrackLayout}); err != nil {
		t.Fatal(err)
	}
	dec := Decide(s, d, "p", a)
	if dec.Action != ActionReuse {
		t.Fatalf("want reuse, got %s: %s", dec.Action, dec.Reason)
	}
	_ = raw
}

func TestDecideRemuxReuse(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	o := fixture.Opts{Durations: []uint32{1000, 2000, 1500}, FastStart: false}
	_, d1, _ := digestOf(t, o)
	if err := s.Upsert(Entry{Content: d1.Content, Container: d1.Container, ParamsKey: "p",
		Status: StatusVerified, Dir: "out", TrackTiming: d1.TrackTiming, TrackLayout: d1.TrackLayout}); err != nil {
		t.Fatal(err)
	}
	o.FastStart = true
	a2, d2, _ := digestOf(t, o)
	if d1.Container == d2.Container {
		t.Fatal("expected a packaging change")
	}
	dec := Decide(s, d2, "p", a2)
	if dec.Action != ActionReuse || !dec.LayoutOnly {
		t.Fatalf("want layout-only reuse, got %+v", dec)
	}
}

func TestDecideContentChangeRecompute(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	o := fixture.Opts{Durations: []uint32{1000, 2000}}
	_, d1, _ := digestOf(t, o)
	_ = s.Upsert(Entry{Content: d1.Content, Container: d1.Container, ParamsKey: "p",
		Status: StatusVerified, Dir: "out", TrackTiming: d1.TrackTiming, TrackLayout: d1.TrackLayout})
	o.Durations = []uint32{1000, 1000} // timing change => different content digest? durations are in content
	a2, d2, _ := digestOf(t, o)
	if d1.Content == d2.Content {
		t.Fatal("timing change must change content digest")
	}
	dec := Decide(s, d2, "p", a2)
	if dec.Action != ActionRecompute {
		t.Fatalf("want recompute, got %s", dec.Action)
	}
}

func TestDecideParamsChange(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	_, d, _ := digestOf(t, fixture.Opts{Durations: []uint32{1000}})
	_ = s.Upsert(Entry{Content: d.Content, Container: d.Container, ParamsKey: "p1",
		Status: StatusVerified, Dir: "out", TrackTiming: d.TrackTiming, TrackLayout: d.TrackLayout})
	dec := Decide(s, d, "p2", nil)
	if dec.Action != ActionRecompute {
		t.Fatalf("different params must not reuse, got %s", dec.Action)
	}
}

func TestDecideArtifactTampered(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	_, d, _ := digestOf(t, fixture.Opts{Durations: []uint32{1000}})
	_ = s.Upsert(Entry{Content: d.Content, Container: d.Container, ParamsKey: "p",
		Status: StatusVerified, Dir: "out", TrackTiming: d.TrackTiming, TrackLayout: d.TrackLayout,
		Artifacts: []Artifact{{Name: "missing.json", Bytes: 1, SHA256: "deadbeef"}}})
	dec := Decide(s, d, "p", nil)
	if dec.Action != ActionRecompute {
		t.Fatalf("missing artifacts must force recompute, got %s", dec.Action)
	}
}
