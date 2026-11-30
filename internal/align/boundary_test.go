package align

import (
	"testing"

	"avcheck/internal/fault"
)

func rep(name string, timescale uint32, frames ...int64) Representation {
	r := Representation{Name: name, Timescale: timescale, TickNS: int64(1e9) / int64(timescale)}
	if timescale == 90000 {
		r.TickNS = 11111 // rounded tick length, as clock reports it
	}
	for _, f := range frames {
		r.Keyframes = append(r.Keyframes, Keyframe{TimeNS: f, DataOffset: f / 1000, Fragment: int(f / 1e8)})
	}
	return r
}

func TestCommonBoundariesExact(t *testing.T) {
	a := rep("video-360p", 90000, 0, 1_000_000_000, 2_000_000_000)
	b := rep("video-720p", 90000, 0, 1_000_000_000, 2_000_000_000)
	res, err := CommonBoundaries([]Representation{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Boundaries) != 3 {
		t.Fatalf("boundaries = %d", len(res.Boundaries))
	}
	for _, bd := range res.Boundaries {
		if bd.MaxErrorTicks > 1 {
			t.Fatalf("error %d ticks", bd.MaxErrorTicks)
		}
		if len(bd.Ticks) != 2 {
			t.Fatalf("tick refs = %d", len(bd.Ticks))
		}
	}
	if res.MaxErrorTicks > 1 {
		t.Fatalf("max error = %d", res.MaxErrorTicks)
	}
}

func TestCommonBoundariesSkipsNonCommon(t *testing.T) {
	a := rep("a", 90000, 0, 1_000_000_000, 1_500_000_000)
	b := rep("b", 90000, 0, 1_000_000_000, 2_000_000_000)
	res, err := CommonBoundaries([]Representation{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Boundaries) != 2 {
		t.Fatalf("boundaries = %+v", res.Boundaries)
	}
	if len(res.Skipped) == 0 {
		t.Fatal("non-common keyframe not reported")
	}
}

func TestCommonBoundariesToleranceOneTick(t *testing.T) {
	a := rep("a", 90000, 0, 1_000_000_000)
	// b's keyframe sits one 90kHz tick (11111ns) late.
	b := rep("b", 90000, 0, 1_000_011_111)
	res, err := CommonBoundaries([]Representation{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Boundaries) != 2 {
		t.Fatalf("boundaries = %+v", res.Boundaries)
	}
	last := res.Boundaries[1]
	if last.MaxErrorTicks != 1 || last.MaxErrorNS != 11111 {
		t.Fatalf("error %+v", last)
	}
	// Two ticks late is no longer a common boundary; only the shared
	// start point survives and the late keyframe is reported as skipped.
	c := rep("c", 90000, 0, 1_000_022_222)
	late, err := CommonBoundaries([]Representation{a, c})
	if err != nil {
		t.Fatal(err)
	}
	if len(late.Boundaries) != 1 || late.Boundaries[0].TimeNS != 0 {
		t.Fatalf("boundaries = %+v", late.Boundaries)
	}
	if len(late.Skipped) == 0 {
		t.Fatal("two-tick offset not reported as skipped")
	}
}

func TestCommonBoundariesRejectsEmpty(t *testing.T) {
	if _, err := CommonBoundaries(nil); err == nil {
		t.Fatal("empty input accepted")
	} else if r, _ := fault.ReasonOf(err); r != fault.ReasonNoKeyframe {
		t.Fatalf("reason = %q", r)
	}
	noKey := rep("x", 90000)
	if _, err := CommonBoundaries([]Representation{noKey}); err == nil {
		t.Fatal("representation without keyframes accepted")
	}
}

func TestSegmentsCoverBoundaries(t *testing.T) {
	a := rep("a", 90000, 0, 1_000_000_000, 2_000_000_000)
	res, err := CommonBoundaries([]Representation{a})
	if err != nil {
		t.Fatal(err)
	}
	segs := res.Segments(3_000_000_000)
	if len(segs) != 3 {
		t.Fatalf("segments = %d", len(segs))
	}
	for i, s := range segs {
		if s.Index != i || s.EndNS <= s.StartNS {
			t.Fatalf("segment %+v", s)
		}
	}
	if segs[2].EndNS != 3_000_000_000 {
		t.Fatalf("last end = %d", segs[2].EndNS)
	}
}
