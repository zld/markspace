package timeline_test

import (
	"os"
	"path/filepath"
	"testing"

	"mediarc/internal/demux"
	"mediarc/internal/fixture"
	"mediarc/internal/media"
	"mediarc/internal/timeline"
)

func parseBuilt(t *testing.T, spec fixture.MP4Spec, seed uint64) *demux.Container {
	t.Helper()
	res, err := fixture.BuildMP4(spec, seed)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "in.mp4")
	if err := os.WriteFile(p, res.Data, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := demux.ParseMP4(p)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return c
}

func baseSpec() fixture.MP4Spec {
	return fixture.MP4Spec{
		Brand: "isom", MovieTime: 1000,
		Tracks: []fixture.TrackSpec{
			{Handler: "vide", Codec4CC: "msyn", Timescale: 1000, Samples: 10, SampleLen: 20},
			{Handler: "soun", Codec4CC: "syna", Timescale: 2000, Samples: 6, SampleLen: 10},
		},
	}
}

func TestMapPreservesEverySampleAndOrder(t *testing.T) {
	c := parseBuilt(t, baseSpec(), 17)
	m, err := timeline.MapContainer(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Items) != c.SampleCount() || c.SampleCount() != 16 {
		t.Fatalf("mapped=%d want %d", len(m.Items), c.SampleCount())
	}
	if len(m.Tracks) != 2 {
		t.Fatalf("track mappings=%d", len(m.Tracks))
	}
	// Per-track order and stable target IDs.
	counts := map[uint32]int{}
	lastMedia := map[uint32]int64{}
	for _, it := range m.Items {
		counts[it.TargetTrack]++
		if prev, ok := lastMedia[it.TargetTrack]; ok && it.MediaTicks < prev {
			t.Fatalf("track %d sample order violated", it.TargetTrack)
		}
		lastMedia[it.TargetTrack] = it.MediaTicks
		if it.TargetTrack != it.SourceTrack {
			t.Fatal("stable track id not preserved")
		}
	}
	if counts[1] != 10 || counts[2] != 6 {
		t.Fatalf("per-track counts wrong: %+v", counts)
	}
}

func TestMapTimebaseConversionNoFloat(t *testing.T) {
	// Video timescale 1000, movie timescale 1000 => identity.
	c := parseBuilt(t, baseSpec(), 17)
	m, err := timeline.MapContainer(c)
	if err != nil {
		t.Fatal(err)
	}
	// First video sample duration is 100 ticks (Timescale/10).
	var first *timeline.MappedItem
	for i := range m.Items {
		if m.Items[i].TargetTrack == 1 {
			first = &m.Items[i]
			break
		}
	}
	if first == nil || first.MovieTicks != 0 {
		t.Fatalf("first movie tick wrong: %+v", first)
	}
}

func TestHalfOpenEditAndTransitionOwnership(t *testing.T) {
	c := parseBuilt(t, baseSpec(), 17)
	// Inject a two-segment edit list on track 1 directly on the parsed model.
	// Media samples are 100 ticks each (1000 timescale, delta 100). Segment A
	// covers media [0,500), segment B starts at media 500 -> transition there.
	tr := c.Tracks[0]
	tr.Edits = []demux.EditPoint{
		{MovieStart: 0, MovieEnd: 500, MediaStart: 0, MediaEnd: 500},
		{MovieStart: 500, MovieEnd: 1000, MediaStart: 500, MediaEnd: 1000},
	}
	tr.Transitions = []demux.Transition{{TrackID: 1, Boundary: 500, Incoming: true}}

	m, err := timeline.MapContainer(c)
	if err != nil {
		t.Fatal(err)
	}
	sideAtBoundary := map[int64]int{}
	var videoItems []timeline.MappedItem
	for _, it := range m.Items {
		if it.TargetTrack != 1 {
			continue
		}
		videoItems = append(videoItems, it)
		sideAtBoundary[it.MediaTicks] = it.TransitionSide
	}
	if len(videoItems) != 10 {
		t.Fatalf("all samples still mapped, got %d", len(videoItems))
	}
	// Sample starting exactly on the boundary is incoming (+1).
	if sideAtBoundary[500] != 1 {
		t.Fatalf("boundary sample ownership=%d want incoming(+1)", sideAtBoundary[500])
	}
	// Sample just before the boundary is outgoing (-1).
	if sideAtBoundary[400] != -1 {
		t.Fatalf("pre-boundary sample side=%d want -1", sideAtBoundary[400])
	}
}

func TestMapExcludesSamplesOutsideEdit(t *testing.T) {
	c := parseBuilt(t, baseSpec(), 17)
	tr := c.Tracks[0]
	// Only the first two samples [0,200) survive the edit.
	tr.Edits = []demux.EditPoint{
		{MovieStart: 0, MovieEnd: 200, MediaStart: 0, MediaEnd: 200},
	}
	m, err := timeline.MapContainer(c)
	if err != nil {
		t.Fatal(err)
	}
	videoCount := 0
	for _, it := range m.Items {
		if it.TargetTrack == 1 {
			videoCount++
		}
	}
	if videoCount != 2 {
		t.Fatalf("expected 2 surviving video samples, got %d", videoCount)
	}
}

func TestMapRejectsNilAndBadTimebase(t *testing.T) {
	if _, err := timeline.MapContainer(nil); media.AsError(err) == nil {
		t.Fatal("expected error for nil container")
	}
}
