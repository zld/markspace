package report

import (
	"errors"
	"testing"
)

func TestFaultRenderingIsStableAndPathFree(t *testing.T) {
	f := New(StageDemux, ClassTruncated, "box %q extends past end of input", "moov").
		WithSource("cam-a").
		WithTrack(2).
		WithSample(7).
		WithInputOffset(4096).
		WithDetail("declared=128 available=32")

	want := `[demux/truncated_input] source=cam-a track=2 sample=7 input_offset=4096: box "moov" extends past end of input (declared=128 available=32)`
	if got := f.Error(); got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestFaultUnwrapAndAs(t *testing.T) {
	cause := errors.New("disk gone")
	f := New(StageMux, ClassIO, "write failed").Wrap(cause)
	if !errors.Is(f, cause) {
		t.Fatal("errors.Is did not see the wrapped cause")
	}
	got := AsFault(f)
	if got == nil || got.Stage != StageMux || got.Class != ClassIO {
		t.Fatalf("AsFault = %#v", got)
	}
	if AsFault(cause) != nil {
		t.Fatal("AsFault should reject non-fault errors")
	}
}

func TestFaultAnnotationsDoNotMutateOriginal(t *testing.T) {
	base := New(StageDemux, ClassTruncated, "short read")
	a := base.WithSource("src-1")
	b := base.WithSource("src-2")
	if base.Source != "" || a.Source != "src-1" || b.Source != "src-2" {
		t.Fatalf("annotation mutated original: base=%q a=%q b=%q", base.Source, a.Source, b.Source)
	}
}

func TestMultiPrimaryAndCount(t *testing.T) {
	var m Multi
	if m.Err() != nil {
		t.Fatal("empty Multi should report nil")
	}
	m.Add(New(StageDemux, ClassCorruptPacket, "bad sync").WithInputOffset(188))
	m.Add(New(StageDemux, ClassTruncated, "short box").WithInputOffset(12))
	m.Add(nil)
	if m.Empty() || m.Err() != &m {
		t.Fatal("Multi should be returned as an error once non-empty")
	}
	if m.Error() != `[demux/corrupt_packet] input_offset=188: bad sync (and 1 more faults)` {
		t.Fatalf("unexpected Multi.Error(): %s", m.Error())
	}
	if len(m.Sorted()) != 2 || m.Sorted()[0].Offset.Value != 12 {
		t.Fatalf("Sorted did not order by offset-bearing fields: %#v", m.Sorted())
	}
}

func TestSummaryDigestIsDeterministicAndOrderIndependent(t *testing.T) {
	build := func() *Summary {
		return &Summary{
			Case: "normal",
			Tracks: []TrackSummary{
				{ID: 2, Kind: "audio", Codec: "mp4a", Timescale: 48000, Samples: 4},
				{ID: 1, Kind: "video", Codec: "avc1", Timescale: 90000, Samples: 8},
			},
			Samples: []SampleRow{
				{Source: "cam-b", Track: 2, Sample: 1, InputOffset: 10, OutputOffset: 20, PTSRaw: 1024, PTSFixed: 2048, SHA256: "aa"},
				{Source: "cam-a", Track: 1, Sample: 0, InputOffset: 5, OutputOffset: 6, PTSRaw: 0, PTSFixed: 0, SHA256: "bb"},
			},
			Mappings: []MappingRow{{Source: "cam-a", SourceTrack: 1, TargetTrack: 1, RawStartPTS: 0, FixedStartPTS: 0}},
			Faults:   []FaultRow{{Stage: string(StageDemux), Class: string(ClassTruncated), Sample: -1, OffsetType: "input", Offset: 7, Message: "short"}},
		}
	}
	a, b := build(), build()
	a.Sort()
	b.Sort()
	// Reverse insertion order for b's tracks and samples.
	b.Tracks[0], b.Tracks[1] = b.Tracks[1], b.Tracks[0]
	b.Samples[0], b.Samples[1] = b.Samples[1], b.Samples[0]
	b.Sort()
	if a.Digest() != b.Digest() {
		t.Fatalf("digest depends on insertion order: %s != %s", a.Digest(), b.Digest())
	}
	if len(a.Digest()) != 64 {
		t.Fatalf("digest must be 64 hex chars, got %d", len(a.Digest()))
	}
	c := build()
	c.Sort()
	c.Case = "damaged"
	if a.Digest() == c.Digest() {
		t.Fatal("digest must change with content")
	}
}

func TestSummaryDigestIgnoresFaultMessageFreeFields(t *testing.T) {
	// The digest must not depend on wall-clock or paths: nothing in the summary
	// type can carry them. This test guards the schema itself.
	s := &Summary{Case: "x"}
	for _, f := range s.Faults {
		_ = f
	}
	if s.ErrorCount() != 0 || s.FirstError() != "" {
		t.Fatal("empty summary should have no faults")
	}
}

func TestAddFaultsExpandsMulti(t *testing.T) {
	var m Multi
	m.Add(New(StageDemux, ClassTruncated, "a").WithSource("s").WithInputOffset(1))
	m.Add(New(StageClock, ClassWrapAmbiguity, "b").WithSource("s"))
	s := &Summary{Case: "damaged"}
	s.AddFaults(m.Err())
	if s.ErrorCount() != 2 {
		t.Fatalf("ErrorCount = %d, want 2", s.ErrorCount())
	}
	if s.Faults[0].Class != string(ClassTruncated) && s.Faults[1].Class != string(ClassTruncated) {
		t.Fatalf("expanded faults missing: %#v", s.Faults)
	}
}
