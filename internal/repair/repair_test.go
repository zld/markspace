package repair_test

import (
	"sort"
	"testing"

	"avpipe/internal/fixture"
	"avpipe/internal/model"
	"avpipe/internal/repair"
	"avpipe/internal/scan"
)

func loadRepair(t *testing.T, c fixture.Case) (*scan.Index, *repair.Report) {
	t.Helper()
	dir := t.TempDir()
	if _, err := fixture.Generate(fixture.Options{Case: c, Out: dir}); err != nil {
		t.Fatalf("generate: %v", err)
	}
	idx, err := scan.Load(scan.Options{InputDir: dir})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return idx, repair.Repair(idx)
}

func TestNormalHasTwoRepairableBoundaries(t *testing.T) {
	_, rep := loadRepair(t, fixture.CaseNormal)
	if rep.Repairable != 2 {
		t.Fatalf("repairable = %d, want 2", rep.Repairable)
	}
	kinds := map[repair.Kind]int{}
	for _, c := range rep.Corrections {
		kinds[c.Kind]++
		if c.CorrectedNS != c.RawNS+c.OffsetNS {
			t.Errorf("correction %s does not satisfy corrected=raw+offset", c.Kind)
		}
		if c.InputOffset <= 0 {
			t.Errorf("correction %s lacks a positive input offset", c.Kind)
		}
		if c.Evidence == "" {
			t.Errorf("correction %s has no evidence", c.Kind)
		}
	}
	if kinds[repair.KindClockWrap] != 1 {
		t.Fatalf("clock_wrap corrections = %d, want 1", kinds[repair.KindClockWrap])
	}
	if kinds[repair.KindSourceSwitch] != 1 {
		t.Fatalf("source_switch corrections = %d, want 1", kinds[repair.KindSourceSwitch])
	}
	for _, tr := range rep.Tracks {
		if tr.Stopped {
			t.Errorf("normal track %d unexpectedly stopped", tr.ID)
		}
	}
}

func TestDamagedLocatesAllFaults(t *testing.T) {
	_, rep := loadRepair(t, fixture.CaseDamaged)
	cases := map[int]struct {
		kind  repair.Kind
		stop  bool
		recov bool
	}{
		1: {repair.KindSourceSwitch, false, true},
		2: {repair.KindClockWrap, false, true},
		3: {repair.KindInvalid, true, false},
	}
	for track, want := range cases {
		tr := rep.TrackByID(track)
		if tr == nil {
			t.Fatalf("track %d missing", track)
		}
		found := false
		for _, c := range tr.Corrections {
			if c.Kind == want.kind {
				found = true
				if c.StopTrack != want.stop {
					t.Errorf("track %d %s stop_track = %t", track, want.kind, c.StopTrack)
				}
				if c.Recoverable != want.recov {
					t.Errorf("track %d %s recoverable = %t", track, want.kind, c.Recoverable)
				}
				if c.InputOffset <= 0 {
					t.Errorf("track %d %s missing offset", track, want.kind)
				}
			}
		}
		if !found {
			t.Fatalf("track %d did not report %s", track, want.kind)
		}
		if tr.Stopped != want.stop {
			t.Errorf("track %d stopped = %t, want %t", track, tr.Stopped, want.stop)
		}
	}
	// The stopped track must not affect the others.
	if rep.TrackByID(1).Stopped || rep.TrackByID(2).Stopped {
		t.Fatal("invalid timestamp on track 3 stopped another track")
	}
}

func TestCorrectedTimelineIsMonotonic(t *testing.T) {
	for _, c := range []fixture.Case{fixture.CaseNormal, fixture.CaseDamaged} {
		t.Run(string(c), func(t *testing.T) {
			_, rep := loadRepair(t, c)
			for _, tr := range rep.Tracks {
				for i := 1; i < len(tr.Samples); i++ {
					prev, cur := tr.Samples[i-1], tr.Samples[i]
					if cur.CorrectedNS < prev.CorrectedNS {
						t.Fatalf("track %d sample %d corrected %d < previous %d", tr.ID, i, cur.CorrectedNS, prev.CorrectedNS)
					}
					if cur.CorrectedNS < prev.EndNS() {
						t.Fatalf("track %d sample %d overlaps previous end", tr.ID, i)
					}
				}
			}
		})
	}
}

func TestTruncatedTrackIsRecoverable(t *testing.T) {
	_, rep := loadRepair(t, fixture.CaseDamaged)
	tr := rep.TrackByID(2)
	if tr.Truncated == 0 {
		t.Fatal("track 2 truncation not recorded")
	}
	var seen bool
	for _, issue := range tr.Issues {
		if issue.Code == model.CodeTruncatedSample {
			seen = true
			if !issue.Recoverable {
				t.Error("truncation marked unrecoverable")
			}
			if issue.Offset <= 0 {
				t.Error("truncation issue lacks offset")
			}
		}
	}
	if !seen {
		t.Fatal("no truncated_sample issue on track 2")
	}
	if tr.Stopped {
		t.Fatal("truncation wrongly stopped the track")
	}
}

func TestSortKeyOrdersByTimeTrackSample(t *testing.T) {
	keys := []model.SortKey{
		{CorrectedNS: 20, TrackID: 2, SampleIndex: 0},
		{CorrectedNS: 10, TrackID: 3, SampleIndex: 5},
		{CorrectedNS: 10, TrackID: 1, SampleIndex: 9},
		{CorrectedNS: 20, TrackID: 1, SampleIndex: 4},
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Less(keys[j]) })
	want := []model.SortKey{
		{CorrectedNS: 10, TrackID: 1, SampleIndex: 9},
		{CorrectedNS: 10, TrackID: 3, SampleIndex: 5},
		{CorrectedNS: 20, TrackID: 1, SampleIndex: 4},
		{CorrectedNS: 20, TrackID: 2, SampleIndex: 0},
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("position %d = %+v, want %+v", i, keys[i], want[i])
		}
	}
}

func TestTimeConversionIsExactForIntegerSeconds(t *testing.T) {
	for _, ts := range []uint32{1, 90, 1000, 90000, 48000} {
		ns, err := model.TicksToNS(int64(ts), ts)
		if err != nil {
			t.Fatalf("timescale %d: %v", ts, err)
		}
		if ns != model.NanoPerSecond {
			t.Fatalf("timescale %d: 1 s = %d ns", ts, ns)
		}
	}
}

func TestUnbackedBackwardJumpStopsTrack(t *testing.T) {
	// A backward jump that is neither wrap-scale nor accompanied by an SSRC
	// change or a near-zero clock restart is undecidable.
	idx := &scan.Index{Plan: model.Plan{Timescale: 90000}, Tracks: []scan.Track{{
		ID: 7, Kind: "video", Timescale: 90000, Complete: true,
		Samples: []scan.Sample{
			{Track: 7, Index: 0, RawTicks: 90000, DurationTicks: 3000, RawNS: model.NanoPerSecond, Clock: model.ClockMP4},
			{Track: 7, Index: 1, RawTicks: 93000, DurationTicks: 3000, RawNS: 1033333333, Clock: model.ClockMP4},
			// Back 1 tick but still far from zero, SSRC unchanged.
			{Track: 7, Index: 2, RawTicks: 92999, DurationTicks: 3000, RawNS: 1033322222, Clock: model.ClockMP4},
		},
	}}}
	rep := repair.Repair(idx)
	tr := rep.TrackByID(7)
	if tr == nil || !tr.Stopped {
		t.Fatal("undecidable backward jump did not stop the track")
	}
	if tr.StopIssue == nil || tr.StopIssue.Code != model.CodeInvalidTimestamp {
		t.Fatal("stop issue missing or wrong code")
	}
	if len(tr.Samples) != 2 {
		t.Fatalf("kept %d samples, want the 2 before the bad boundary", len(tr.Samples))
	}
	if tr.StopIssue.Offset != 0 && tr.StopIssue.Offset <= 0 {
		t.Fatal("stop issue lacks an offset")
	}
}
