package ingest

import (
	"testing"

	"streamcheck/fixture"
	"streamcheck/timeline"
)

func TestParseFragmentRoundtrip(t *testing.T) {
	src := fixture.BuildSource(fixture.RenditionLow, 160, 90)
	data, err := fixture.WriteFragment(fixture.VideoTrackID, 1, 0,
		fixtureSamples(src, 0), fixtureEmsg())
	if err != nil {
		t.Fatal(err)
	}
	bag := &timeline.ErrorBag{}
	frag := ParseFragment(FragmentFile{
		Track: "v", Kind: timeline.KindVideo, Data: data,
		TimeBase: timeline.Rate{Num: fixture.VideoTimeScale, Den: 1},
	}, bag)
	if bag.Count() != 0 {
		t.Fatalf("clean fragment produced errors: %v", bag.All())
	}
	if len(frag.Samples) != fixture.FramesPerSegment {
		t.Fatalf("samples=%d, want %d", len(frag.Samples), fixture.FramesPerSegment)
	}
	if !frag.Samples[0].Keyframe || frag.Samples[1].Keyframe {
		t.Fatal("keyframe flags not recovered")
	}
	if len(frag.Events) != 1 || frag.Events[0].Kind != timeline.KindEmsg {
		t.Fatalf("emsg event not recovered: %+v", frag.Events)
	}
	if frag.CommonStart.Value != 0 {
		t.Fatalf("common start = %d, want 0", frag.CommonStart.Value)
	}
}

func TestParseFragmentTruncatedEmsgResync(t *testing.T) {
	src := fixture.BuildSource(fixture.RenditionLow, 160, 90)
	data, _ := fixture.WriteFragment(fixture.VideoTrackID, 1, 0,
		fixtureSamples(src, 0), fixtureEmsg())
	damaged := fixture.TruncateFirstEmsgExported(data)
	bag := &timeline.ErrorBag{}
	frag := ParseFragment(FragmentFile{
		Track: "v", Kind: timeline.KindVideo, Data: damaged,
		TimeBase: timeline.Rate{Num: fixture.VideoTimeScale, Den: 1},
	}, bag)
	if bag.Count() == 0 {
		t.Fatal("expected a recoverable emsg error")
	}
	var found bool
	for _, e := range bag.All() {
		if e.Op == "emsg" && e.Recoverable {
			found = true
		}
	}
	if !found {
		t.Fatal("truncated emsg not reported as recoverable")
	}
	// The moof after the bad emsg must still be scanned.
	if len(frag.Samples) != fixture.FramesPerSegment {
		t.Fatalf("recovered samples=%d, want %d", len(frag.Samples), fixture.FramesPerSegment)
	}
}

func TestParseFragmentMissingMoof(t *testing.T) {
	// A bare styp with no moof yields a non-recoverable parse error.
	styp := make([]byte, 24)
	copy(styp[4:], "styp")
	bag := &timeline.ErrorBag{}
	frag := ParseFragment(FragmentFile{
		Track: "v", Kind: timeline.KindVideo, Data: styp,
		TimeBase: timeline.Rate{Num: fixture.VideoTimeScale, Den: 1},
	}, bag)
	if len(frag.Samples) != 0 || bag.FatalCount() != 1 {
		t.Fatalf("expected one fatal error, got %d", bag.Count())
	}
}

func fixtureSamples(src *fixture.Source, seg int) []fixture.SampleSpec {
	out := make([]fixture.SampleSpec, fixture.FramesPerSegment)
	for i := 0; i < fixture.FramesPerSegment; i++ {
		idx := seg*fixture.FramesPerSegment + i
		out[i] = fixture.SampleSpec{
			Payload:  src.Frames[idx].Payload,
			Duration: fixture.FrameDuration(idx),
			Keyframe: src.Frames[idx].Keyframe,
		}
	}
	return out
}

func fixtureEmsg() []fixture.EmsgSpec {
	return []fixture.EmsgSpec{{
		Timescale: fixture.VideoTimeScale, PresentationTimeDelta: 100,
		EventDuration: 500, ID: 1, Scheme: "urn:x", Value: "v", Message: []byte{1, 2},
	}}
}
