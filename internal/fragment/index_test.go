package fragment

import (
	"testing"
)

func TestIndexSequenceGapKeepsFragments(t *testing.T) {
	spec := basicSpec()
	spec.SequenceOverrides = map[int]uint32{2: 99}
	seg := parseOK(t, spec)
	if len(seg.Fragments) != 4 {
		t.Fatalf("fragments = %d", len(seg.Fragments))
	}
	ix, err := BuildIndex(seg)
	if err != nil {
		t.Fatal(err)
	}
	if len(ix.Gaps) != 2 {
		t.Fatalf("gaps = %+v", ix.Gaps)
	}
	if ix.Gaps[0].Missing != 96 || ix.Gaps[0].Previous != 2 || ix.Gaps[0].Found != 99 {
		t.Fatalf("gap %+v", ix.Gaps[0])
	}
	if ix.Gaps[1].Found != 4 || ix.Gaps[1].Missing != 0 {
		t.Fatalf("regression gap %+v", ix.Gaps[1])
	}
	// Every fragment still contributes runs.
	if len(ix.Runs) != 8 {
		t.Fatalf("runs = %d", len(ix.Runs))
	}
}

func TestIndexTfdtRebase(t *testing.T) {
	spec := basicSpec()
	spec.TfdtOverrides = map[[2]uint32]uint64{{3, 1}: 10}
	seg := parseOK(t, spec)
	ix, err := BuildIndex(seg)
	if err != nil {
		t.Fatal(err)
	}
	if len(ix.Rebases) != 1 {
		t.Fatalf("rebases = %+v", ix.Rebases)
	}
	rb := ix.Rebases[0]
	if rb.BeforeTicks != 10 || rb.TrackID != 1 || rb.FragmentIndex != 3 {
		t.Fatalf("rebase %+v", rb)
	}
	// Track 1 had 3 fragments * 2 samples * 3000 ticks = 18000 ticks.
	if rb.AfterTicks != 18000 {
		t.Fatalf("after ticks = %d", rb.AfterTicks)
	}
	if rb.BeforeNS >= rb.AfterNS {
		t.Fatalf("nanosecond record %+v", rb)
	}
	last := ix.Samples(1)
	if len(last) != 8 {
		t.Fatalf("video samples = %d", len(last))
	}
	if last[len(last)-1].DecodeNS <= last[len(last)-2].DecodeNS {
		t.Fatal("rebase did not keep the timeline monotonic")
	}
}

func TestIndexDeterministic(t *testing.T) {
	spec := basicSpec()
	spec.SequenceOverrides = map[int]uint32{2: 99}
	spec.TfdtOverrides = map[[2]uint32]uint64{{3, 1}: 10}
	seg := parseOK(t, spec)
	a, err := BuildIndex(seg)
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildIndex(seg)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Runs) != len(b.Runs) {
		t.Fatalf("run counts differ")
	}
	for i := range a.Runs {
		if a.Runs[i].BaseTicks != b.Runs[i].BaseTicks {
			t.Fatalf("run %d differs", i)
		}
		for j := range a.Runs[i].Samples {
			if a.Runs[i].Samples[j].DecodeNS != b.Runs[i].Samples[j].DecodeNS {
				t.Fatalf("run %d sample %d differs", i, j)
			}
		}
	}
}

func TestKeyframesUseSyncFlag(t *testing.T) {
	seg := parseOK(t, basicSpec())
	ix, err := BuildIndex(seg)
	if err != nil {
		t.Fatal(err)
	}
	kf := ix.Keyframes(1)
	if len(kf) != 4 {
		t.Fatalf("video keyframes = %d", len(kf))
	}
	for _, k := range kf {
		if !k.Sync {
			t.Fatal("non-sync sample indexed as keyframe")
		}
	}
	if len(ix.Keyframes(2)) != 0 {
		t.Fatal("audio track should have no video-style sync samples")
	}
}

func TestMissingTfdtContinuesFromTrackEnd(t *testing.T) {
	spec := basicSpec()
	spec.TfdtOverrides = nil
	seg := parseOK(t, spec)
	// Remove the tfdt from the second fragment's traf by dropping the run's
	// base time; simulate by setting the tfdt offset to -1.
	seg.Fragments[1].Tracks[0].TfdtOffset = -1
	ix, err := BuildIndex(seg)
	if err != nil {
		t.Fatal(err)
	}
	var found *TrackRun
	for i := range ix.Runs {
		if ix.Runs[i].FragmentIndex == 1 && ix.Runs[i].TrackID == 1 {
			found = &ix.Runs[i]
		}
	}
	if found == nil {
		t.Fatal("missing run")
	}
	// Track 1 fragment 0 covered 6000 ticks, so the continuation starts there.
	if found.BaseTicks != 6000 {
		t.Fatalf("continuation base = %d, want 6000", found.BaseTicks)
	}
}

func TestIndexFatalOffsetMissingTrack(t *testing.T) {
	seg := parseOK(t, basicSpec())
	seg.Fragments[0].Tracks[0].TrackID = 42
	ix, err := BuildIndex(seg)
	if err != nil {
		t.Fatal(err)
	}
	if len(ix.Rebases) == 0 || ix.Rebases[0].Reason == "" {
		t.Fatalf("unknown track not recorded: %+v", ix.Rebases)
	}
	if ix.Runs[0].TrackID == 42 {
		t.Fatalf("unknown track should not enter the timeline: %+v", ix.Runs[0])
	}
}
