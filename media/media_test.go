package media

import (
	"os"
	"path/filepath"
	"testing"

	"mediasync/model"
)

func TestWriteParseRoundTripVFR(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seg.m4s")
	spec := WriteSpec{
		Timescale: 1000,
		Deltas:    []uint32{10, 25, 7, 40}, // explicit variable frame durations
		Payloads: [][]byte{
			{1, 2, 3},
			{0, 0, 0}, // silent
			{4, 5},
			{9, 9, 9, 9},
		},
	}
	if err := WriteMP4File(path, spec); err != nil {
		t.Fatal(err)
	}
	seg, err := ParseMP4(path)
	if err != nil {
		t.Fatal(err)
	}
	if seg.Timescale != 1000 || len(seg.Samples) != 4 {
		t.Fatalf("unexpected segment: %+v", seg)
	}
	// VFR timing must come from stts deltas, not fixed frame spacing.
	wantStart := []int64{0, 10_000_000, 35_000_000, 42_000_000}
	wantDelta := []int64{10_000_000, 25_000_000, 7_000_000, 40_000_000}
	for i, s := range seg.Samples {
		if s.StartNS != wantStart[i] || s.DeltaNS != wantDelta[i] {
			t.Fatalf("sample %d start=%d delta=%d", i, s.StartNS, s.DeltaNS)
		}
	}
}

func TestTruncatedMediaReportedWithOffset(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seg.m4s")
	spec := WriteSpec{
		Timescale: 1000,
		Deltas:    []uint32{10, 10},
		Payloads:  [][]byte{{1, 2, 3, 4}, {5, 6, 7, 8}},
	}
	if err := WriteMP4File(path, spec); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Cut the file inside the mdat payload.
	cut := append([]byte(nil), raw[:len(raw)-3]...)
	if err := os.WriteFile(path, cut, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = ParseMP4(path)
	me := model.AsMediaError(err)
	if me == nil || me.Category != model.CatTruncatedMedia {
		t.Fatalf("want TRUNCATED_MEDIA, got %v", err)
	}
	if me.Offset < 0 {
		t.Fatal("truncation offset not annotated")
	}
}

func TestSilenceDetection(t *testing.T) {
	seg := &Segment{Source: "seg", Timescale: 1000, Samples: []Sample{
		{Index: 0, StartNS: 0, DeltaNS: 10_000_000, Payload: []byte{0, 0}},
		{Index: 1, StartNS: 10_000_000, DeltaNS: 10_000_000, Payload: []byte{0, 1}},
		{Index: 2, StartNS: 20_000_000, DeltaNS: 10_000_000, Payload: []byte{9}},
		{Index: 3, StartNS: 30_000_000, DeltaNS: 10_000_000, Payload: []byte{0}},
		{Index: 4, StartNS: 40_000_000, DeltaNS: 10_000_000, Payload: []byte{0, 0, 0}},
	}}
	intervals := DetectSilence(seg, SilenceConfig{Threshold: 0, MinWindowSamples: 2})
	if len(intervals) != 1 {
		t.Fatalf("want 1 silence interval, got %d", len(intervals))
	}
	iv := intervals[0]
	// Only the trailing two-sample run meets the 2-sample window.
	if iv.StartSample != 3 || iv.EndSample != 5 || iv.SampleCount != 2 {
		t.Fatalf("interval bounds wrong: %+v", iv)
	}
	if iv.StartNS != 30_000_000 || iv.EndNS != 50_000_000 || iv.ZeroBytes != 4 {
		t.Fatalf("interval stats wrong: %+v", iv)
	}
}

func TestFingerprintDedupIdempotent(t *testing.T) {
	mk := func() []Sample {
		return []Sample{
			{Index: 0, StartNS: 0, DeltaNS: 10, Size: 2, Payload: []byte{1, 2}},
			{Index: 1, StartNS: 10, DeltaNS: 10, Size: 2, Payload: []byte{1, 2}}, // dup of 0
			{Index: 2, StartNS: 20, DeltaNS: 10, Size: 2, Payload: []byte{3, 4}},
		}
	}
	run := func() int {
		tbl := NewFingerprintTable()
		for i := range mk() {
			s := mk()[i]
			tbl.Add("seg.m4s", &s)
		}
		return tbl.DuplicateCount()
	}
	first := run()
	second := run()
	if first != 1 || second != 1 {
		t.Fatalf("duplicate count must be stable across runs, got %d then %d", first, second)
	}
	// Duplicate row retains its source reference and the original's source.
	tbl := NewFingerprintTable()
	samples := mk()
	tbl.Add("seg.m4s", &samples[0])
	fp := tbl.Add("copy.m4s", &samples[1])
	if fp.DuplicateOf == "" || fp.Source != "copy.m4s" {
		t.Fatalf("duplicate must preserve source refs: %+v", fp)
	}
}
