package fragment

import (
	"testing"

	"avcheck/internal/fault"
	"avcheck/internal/fixture"
)

func basicSpec() fixture.Spec {
	return fixture.Spec{
		Name:          "basic",
		FragmentCount: 4,
		Tracks: []fixture.Track{
			{ID: 1, Timescale: 90000, Handler: "vide", Width: 640, Height: 360,
				Color:          &fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1, FullRange: true},
				SampleDuration: 3000, SampleSize: 100, SyncEvery: 2, SamplesPerFragment: 2},
			{ID: 2, Timescale: 48000, Handler: "soun", ChannelCount: 6, SampleRate: 48000,
				HasChnl: true, ChnlLayout: 3, SampleDuration: 1024, SampleSize: 50, SamplesPerFragment: 3},
		},
	}
}

func build(t *testing.T, spec fixture.Spec) []byte {
	t.Helper()
	data, _, err := fixture.Build(spec)
	if err != nil {
		t.Fatalf("fixture.Build: %v", err)
	}
	return data
}

func parseOK(t *testing.T, spec fixture.Spec) *Segment {
	t.Helper()
	seg, err := Parse(build(t, spec))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return seg
}

func TestParseInitAndFragments(t *testing.T) {
	seg := parseOK(t, basicSpec())
	if len(seg.Init.Tracks) != 2 {
		t.Fatalf("tracks = %d", len(seg.Init.Tracks))
	}
	vid := seg.Init.Track(1)
	if vid == nil || vid.Timescale != 90000 || vid.Handler != "vide" || vid.SampleEntryType != "avc1" {
		t.Fatalf("video track %+v", vid)
	}
	if len(vid.Colors) != 1 || vid.Colors[0].Primaries != 1 {
		t.Fatalf("video colors %+v", vid.Colors)
	}
	aud := seg.Init.Track(2)
	if aud == nil || aud.ChannelCount != 6 || aud.SampleRateHz != 48000 || aud.Chnl == nil {
		t.Fatalf("audio track %+v", aud)
	}
	if len(seg.Fragments) != 4 {
		t.Fatalf("fragments = %d", len(seg.Fragments))
	}
	f := seg.Fragments[0]
	if f.SequenceNumber != 1 || len(f.Tracks) != 2 {
		t.Fatalf("fragment %+v", f)
	}
	if got := len(f.Tracks[0].Samples); got != 2 {
		t.Fatalf("video samples = %d", got)
	}
	if got := len(f.Tracks[1].Samples); got != 3 {
		t.Fatalf("audio samples = %d", got)
	}
	// Sample byte ranges must land inside the following mdat payload.
	for _, tf := range f.Tracks {
		for _, s := range tf.Samples {
			if s.DataOffset < f.MdatPayloadOffset || s.DataOffset+int64(s.Size) > f.MdatPayloadOffset+f.MdatSize {
				t.Fatalf("sample %d offset %d outside mdat", s.Number, s.DataOffset)
			}
		}
	}
	if len(seg.Faults) != 0 {
		t.Fatalf("unexpected faults %+v", seg.Faults)
	}
}

func TestParseTruncatedMdatIsolatesFragment(t *testing.T) {
	spec := basicSpec()
	spec.CorruptMdat = true
	seg := parseOK(t, spec)
	if len(seg.Fragments) != 3 {
		t.Fatalf("fragments = %d, want 3 good", len(seg.Fragments))
	}
	if len(seg.Faults) == 0 {
		t.Fatal("truncated mdat produced no fault")
	}
	rec := seg.Faults[0]
	if rec.Reason != string(fault.ReasonSampleOutOfRange) || rec.Offset < 0 {
		t.Fatalf("fault %+v", rec)
	}
	if rec.Fragment != 3 {
		t.Fatalf("fault fragment = %d", rec.Fragment)
	}
}

func TestParseInvalidTimescale(t *testing.T) {
	spec := basicSpec()
	spec.Timescale0 = true
	seg := parseOK(t, spec)
	if len(seg.Init.Tracks) != 1 {
		t.Fatalf("tracks = %d, want audio only", len(seg.Init.Tracks))
	}
	found := false
	for _, rec := range seg.Faults {
		if rec.Reason == string(fault.ReasonInvalidTimescale) {
			found = true
			if rec.Offset <= 0 {
				t.Fatalf("timescale fault offset = %d", rec.Offset)
			}
		}
	}
	if !found {
		t.Fatalf("no timescale fault in %+v", seg.Faults)
	}
}

func TestParseTruncatedBox(t *testing.T) {
	data := build(t, basicSpec())
	// Chop the file mid-box so the last moof declares more bytes than exist.
	bad := data[:len(data)-120]
	_, err := Parse(bad)
	if err == nil {
		t.Fatal("truncated input accepted")
	}
	if _, ok := fault.OffsetOf(err); !ok {
		t.Fatalf("fatal error has no offset: %v", err)
	}
	if r, _ := fault.ReasonOf(err); r != fault.ReasonTruncatedBox && r != fault.ReasonMissingBox {
		t.Fatalf("reason = %q", r)
	}
}

func TestParseRejectsOversizedBox(t *testing.T) {
	// A single box claiming to exceed the per-fragment byte limit must be
	// rejected before any payload is read.
	buf := make([]byte, 16)
	buf[0] = 0x7f
	copy(buf[4:], "mdat")
	if _, err := readHeader(buf, 0, int64(len(buf))); err == nil {
		t.Fatal("oversized box accepted")
	} else if r, _ := fault.ReasonOf(err); r != fault.ReasonLengthOverflow {
		t.Fatalf("reason = %q", r)
	}
}

func TestParseEmptyInput(t *testing.T) {
	if _, err := Parse(nil); err == nil {
		t.Fatal("empty input accepted")
	}
}

func TestWalkBoxesBoundsChecks(t *testing.T) {
	// A box whose declared size runs past the buffer.
	buf := []byte{0x00, 0x00, 0x00, 0x20, 'm', 'o', 'o', 'f'}
	_, err := readHeader(buf, 0, int64(len(buf)))
	if err == nil {
		t.Fatal("overrun header accepted")
	}
	if r, _ := fault.ReasonOf(err); r != fault.ReasonTruncatedBox {
		t.Fatalf("reason = %q", r)
	}
	if _, err := readHeader(buf[:4], 0, 4); err == nil {
		t.Fatal("short header accepted")
	}
}
