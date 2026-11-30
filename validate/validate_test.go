package validate

import (
	"testing"

	"streamcheck/timeline"
)

func ctk(v int64) timeline.Ticks {
	return timeline.Ticks{Value: v, TimeBase: timeline.CommonTimeBase}
}

func mkRenditionWithEvents(events []timeline.TimedEvent) *timeline.Rendition {
	r := &timeline.Rendition{ID: "r", Events: events}
	// One video fragment spanning common ticks [0, 810000).
	r.Segments = append(r.Segments, &timeline.MediaFragment{
		Kind:        timeline.KindVideo,
		CommonStart: ctk(0),
		CommonEnd:   ctk(810000),
	})
	return r
}

func TestEventsInBoundsAccepted(t *testing.T) {
	ev := timeline.TimedEvent{
		Kind: timeline.KindSubtitle, ID: "ok", RawOffset: 10, InBounds: true,
		CommonTime: ctk(1000), CommonEnd: ctk(2000),
	}
	rends := map[string]*timeline.Rendition{"r": mkRenditionWithEvents([]timeline.TimedEvent{ev})}
	bag := &timeline.ErrorBag{}
	if rejected := Events(rends, bag); rejected != 0 {
		t.Fatalf("in-bounds event rejected: %d", rejected)
	}
	if !rends["r"].Events[0].InBounds {
		t.Fatal("in-bounds event flag flipped")
	}
}

func TestEventsOutOfBoundsRejectedButKept(t *testing.T) {
	good := timeline.TimedEvent{Kind: timeline.KindChapter, ID: "good", RawOffset: 5, InBounds: true, CommonTime: ctk(100)}
	bad := timeline.TimedEvent{Kind: timeline.KindSubtitle, ID: "bad", RawOffset: 77, InBounds: true, CommonTime: ctk(900000)}
	rends := map[string]*timeline.Rendition{"r": mkRenditionWithEvents([]timeline.TimedEvent{good, bad})}
	bag := &timeline.ErrorBag{}
	rejected := Events(rends, bag)
	if rejected != 1 {
		t.Fatalf("rejected=%d, want 1", rejected)
	}
	if rends["r"].Events[1].InBounds {
		t.Fatal("out-of-bounds event not flagged")
	}
	// The error record preserves the original source offset.
	var sawOffset bool
	for _, e := range bag.All() {
		if e.ByteOffset == 77 && e.Stage == timeline.StageValidate {
			sawOffset = true
		}
	}
	if !sawOffset {
		t.Fatal("out-of-bounds error lost its source offset")
	}
}

func TestBoundariesWithinOneTick(t *testing.T) {
	rends := map[string]*timeline.Rendition{}
	for _, id := range []string{"a", "b"} {
		r := &timeline.Rendition{ID: id}
		for seg := 0; seg < 3; seg++ {
			off := int64(0)
			if id == "b" {
				off = 1
			}
			start := int64(seg*270000) + off
			r.Segments = append(r.Segments, &timeline.MediaFragment{
				Kind: timeline.KindVideo, CommonStart: ctk(start), CommonEnd: ctk(start + 270000),
			})
		}
		rends[id] = r
	}
	maxErr, errs := Boundaries(rends)
	if maxErr != 1 || len(errs) != 0 {
		t.Fatalf("maxErr=%d errs=%d, want 1 and none", maxErr, len(errs))
	}
}

func TestBoundariesExceedingOneTickFail(t *testing.T) {
	rends := map[string]*timeline.Rendition{}
	for _, id := range []string{"a", "b"} {
		r := &timeline.Rendition{ID: id}
		off := int64(0)
		if id == "b" {
			off = 5
		}
		r.Segments = append(r.Segments, &timeline.MediaFragment{
			Kind: timeline.KindVideo, CommonStart: ctk(off), CommonEnd: ctk(270000),
		})
		rends[id] = r
	}
	maxErr, errs := Boundaries(rends)
	if maxErr <= 1 || len(errs) == 0 {
		t.Fatalf("expected boundary failure, maxErr=%d errs=%d", maxErr, len(errs))
	}
}

func TestReportPassAndGaps(t *testing.T) {
	bag := &timeline.ErrorBag{}
	bag.Add(timeline.NewError("t", timeline.StageParse, "rtp", 9, true, "gap"))
	gaps := map[string][]timeline.PacketGap{
		"t": {{Track: "t", FirstSeq: 5, LastSeq: 7, Count: 3, ByteOffset: 9}},
	}
	rep := Build(bag, gaps, 0, 0)
	if !rep.Pass || rep.FatalErrors != 0 || rep.RecoverableErrors != 1 {
		t.Fatalf("report pass=%t fatal=%d rec=%d", rep.Pass, rep.FatalErrors, rep.RecoverableErrors)
	}
	if len(rep.Gaps) != 1 || rep.Gaps[0].Missing != 3 {
		t.Fatalf("gap summary wrong: %+v", rep.Gaps)
	}
}
