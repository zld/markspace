package transform

import (
	"testing"

	"streamcheck/timeline"
)

func mkVideoFrag(start, end int64, keyframe bool) *timeline.MediaFragment {
	return &timeline.MediaFragment{
		Kind:        timeline.KindVideo,
		CommonStart: timeline.Ticks{Value: start, TimeBase: timeline.CommonTimeBase},
		CommonEnd:   timeline.Ticks{Value: end, TimeBase: timeline.CommonTimeBase},
		Samples:     []timeline.RawSample{{Keyframe: keyframe}},
	}
}

func mkRendition(starts ...int64) *timeline.Rendition {
	r := &timeline.Rendition{TimeBase: timeline.CommonTimeBase}
	for _, s := range starts {
		r.Segments = append(r.Segments, mkVideoFrag(s, s+270000, true))
	}
	return r
}

func TestAlignRenditionsExact(t *testing.T) {
	rends := map[string]*timeline.Rendition{
		"hi": mkRendition(0, 270000, 540000),
		"lo": mkRendition(0, 270000, 540000),
	}
	bag := &timeline.ErrorBag{}
	rep := AlignRenditions(rends, DefaultAlignConfig(), bag)
	if rep.Rejected {
		t.Fatalf("exact alignment rejected: %s", rep.RejectReason)
	}
	if len(rep.Boundaries) != 3 || rep.MaxErrorTicks != 0 {
		t.Fatalf("boundaries=%d maxErr=%d", len(rep.Boundaries), rep.MaxErrorTicks)
	}
}

func TestAlignRenditionsOneTickSkew(t *testing.T) {
	rends := map[string]*timeline.Rendition{
		"hi": mkRendition(0, 270000, 540000),
		"lo": mkRendition(1, 270001, 540001), // one common tick late
	}
	bag := &timeline.ErrorBag{}
	rep := AlignRenditions(rends, DefaultAlignConfig(), bag)
	if rep.Rejected {
		t.Fatalf("one-tick skew must be allowed: %s", rep.RejectReason)
	}
	if rep.MaxErrorTicks != 1 {
		t.Fatalf("maxErr=%d, want 1", rep.MaxErrorTicks)
	}
}

func TestAlignRenditionsExcessiveSkewRejected(t *testing.T) {
	rends := map[string]*timeline.Rendition{
		"hi": mkRendition(0, 270000, 540000),
		"lo": mkRendition(5, 270005, 540005), // five ticks beyond the limit
	}
	bag := &timeline.ErrorBag{}
	rep := AlignRenditions(rends, DefaultAlignConfig(), bag)
	if !rep.Rejected {
		t.Fatal("skew beyond one tick must be rejected")
	}
	if bag.FatalCount() == 0 {
		t.Fatal("rejected alignment must record a fatal error")
	}
}

func TestAlignIgnoresAudioFragments(t *testing.T) {
	hi := mkRendition(0, 270000)
	// Interleave an audio fragment; it must not create extra boundaries.
	hi.Segments = append([]*timeline.MediaFragment{{
		Kind:        timeline.KindAudio,
		CommonStart: timeline.Ticks{Value: 0, TimeBase: timeline.CommonTimeBase},
		CommonEnd:   timeline.Ticks{Value: 270000, TimeBase: timeline.CommonTimeBase},
		Samples:     []timeline.RawSample{{Keyframe: true}},
	}}, hi.Segments...)
	rends := map[string]*timeline.Rendition{
		"hi": hi,
		"lo": mkRendition(0, 270000),
	}
	bag := &timeline.ErrorBag{}
	rep := AlignRenditions(rends, DefaultAlignConfig(), bag)
	if rep.Rejected {
		t.Fatalf("audio fragments broke alignment: %s", rep.RejectReason)
	}
	if len(rep.Boundaries) != 2 {
		t.Fatalf("boundaries=%d, want 2 (video only)", len(rep.Boundaries))
	}
}
