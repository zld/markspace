package subtitle

import (
	"strings"
	"testing"

	"mediasync/internal/fault"
	"mediasync/internal/timeline"
)

const sampleSRT = `1
00:00:00,500 --> 00:00:02,000
#anchor:line-1
Hello, 世界

2
00:00:02,100 --> 00:00:04,000
Second line

3
00:00:04,000 --> 00:00:03,000
Backwards

`

func TestParseSRTCues(t *testing.T) {
	doc, err := ParseSRT(strings.NewReader(sampleSRT), 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Cues) != 3 {
		t.Fatalf("cues = %d, want 3", len(doc.Cues))
	}
	if doc.Cues[0].Start != 500 || doc.Cues[0].End != 2000 {
		t.Fatalf("cue timing = %+v", doc.Cues[0])
	}
	if doc.Cues[0].Anchor != "line-1" {
		t.Fatalf("anchor = %q", doc.Cues[0].Anchor)
	}
	if !strings.Contains(doc.Cues[0].Text, "世界") || strings.Contains(doc.Cues[0].Text, "#anchor") {
		t.Fatalf("text = %q", doc.Cues[0].Text)
	}
	if doc.Cues[2].End != 3000 {
		t.Fatalf("inverted cue should still parse, got %+v", doc.Cues[2])
	}
}

func TestParseClockFormats(t *testing.T) {
	cases := map[string]int64{
		"00:00:01,500":  1500,
		"01:02:03.004":  3723004,
		"00:00:00,000":  0,
		"-00:00:01,000": -1000,
		"2:00:00,0":     7200000,
	}
	for in, want := range cases {
		got, err := parseClock(in)
		if err != nil || got != want {
			t.Fatalf("parseClock(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "00:61:00,000", "00:00:60,000", "abc", "00:00:01,500 tail"} {
		if _, err := parseClock(bad); err == nil {
			t.Fatalf("parseClock(%q) should fail", bad)
		}
	}
	if FormatMS(3723004) != "01:02:03,004" {
		t.Fatalf("FormatMS = %q", FormatMS(3723004))
	}
}

func TestParseSRTMalformedBlocks(t *testing.T) {
	src := "orphan text before timing\n\n1\n00:00:01,000 --> 00:00:02,000\nA\n00:00:03,000 --> 00:00:04,000\nB\n"
	doc, _ := ParseSRT(strings.NewReader(src), 3)
	if len(doc.Cues) != 2 {
		t.Fatalf("cues = %d, want 2", len(doc.Cues))
	}
	kinds := map[fault.Kind]int{}
	for _, f := range doc.Faults.Faults {
		kinds[f.Kind]++
		if f.TrackID != 3 || !f.HasTrack {
			t.Fatalf("fault not located on track: %+v", f)
		}
	}
	if kinds[fault.KindMissingAnchor] == 0 || kinds[fault.KindIncompleteHeader] == 0 {
		t.Fatalf("malformed blocks not reported: %+v", doc.Faults.Faults)
	}
}

func subtitleGraph(t *testing.T) (*timeline.Graph, *Document) {
	t.Helper()
	g, err := timeline.NewGraph(timeline.MustRational(90000, 1))
	if err != nil {
		t.Fatal(err)
	}
	add := func(tr timeline.Track) {
		if err := g.Add(tr); err != nil {
			t.Fatal(err)
		}
	}
	add(timeline.Track{ID: 1, Kind: timeline.KindVideo, Name: "video", Timescale: timeline.MustRational(90000, 1), DurationTicks: 90000 * 5})
	add(timeline.Track{ID: 2, Kind: timeline.KindAudio, Name: "dialogue", Timescale: timeline.MustRational(48000, 1), DurationTicks: 48000 * 5, Deps: []uint32{1}})
	add(timeline.Track{ID: 3, Kind: timeline.KindSubtitle, Name: "subs", Timescale: timeline.MustRational(1000, 1), DurationTicks: 5000, Deps: []uint32{2}})
	doc, err := ParseSRT(strings.NewReader(sampleSRT), 3)
	if err != nil {
		t.Fatal(err)
	}
	return g, &doc
}

func TestBindLocatesNegativeAndOutOfExtentCues(t *testing.T) {
	g, doc := subtitleGraph(t)
	rep := doc.Bind(g)
	kinds := map[fault.Kind]int{}
	for _, f := range rep.Faults {
		kinds[f.Kind]++
		if f.Kind == fault.KindNegativeDuration {
			if f.Ticks == nil || f.TrackID != 3 {
				t.Fatalf("negative cue not located: %+v", f)
			}
		}
	}
	if kinds[fault.KindNegativeDuration] != 1 {
		t.Fatalf("negative cue duration not reported: %+v", rep.Faults)
	}

	doc.Cues = append(doc.Cues, Cue{Index: 9, Start: 6000, End: 7000})
	rep = doc.Bind(g)
	found := false
	for _, f := range rep.Faults {
		if f.Kind == fault.KindAlignment && f.Ticks != nil && f.Ticks.Start == 6000 {
			found = true
		}
	}
	if !found {
		t.Fatalf("out-of-extent cue not reported: %+v", rep.Faults)
	}
}

func TestBindUnknownTrack(t *testing.T) {
	g, _ := subtitleGraph(t)
	doc := Document{Track: 42}
	rep := doc.Bind(g)
	if !rep.HasErrors() || rep.Faults[0].Kind != fault.KindMissingAnchor {
		t.Fatalf("unknown track not reported: %+v", rep.Faults)
	}
}

func TestMatchAnchors(t *testing.T) {
	g, doc := subtitleGraph(t)
	// Dialogue track runs at 48000 ticks/s; the cue starts at 500 ms. A line
	// at 48000 ticks is 1 s, so this cue should be 500 ticks late.
	refs := []AnchorRef{{Name: "line-1", Tick: 48000}, {Name: "unused", Tick: 0}}
	maxErr, rep := doc.MatchAnchors(g, 2, refs, 400)
	if maxErr != 500 {
		t.Fatalf("maxErr = %d, want 500", maxErr)
	}
	if !rep.HasErrors() {
		t.Fatalf("over-tolerance offset not reported: %+v", rep.Faults)
	}
	f := rep.Faults[0]
	if f.TrackID != 3 || f.Ticks == nil || f.Ticks.Start != 500 {
		t.Fatalf("alignment fault not located: %+v", f)
	}
	// A ref at 24000 dialogue ticks is 500 ms, exactly the cue start.
	refs = []AnchorRef{{Name: "line-1", Tick: 24000}}
	if err, rep := doc.MatchAnchors(g, 2, refs, 0); err != 0 || rep.HasErrors() {
		t.Fatalf("aligned cue reported: err=%d %+v", err, rep.Faults)
	}
}

func TestMatchAnchorsMissingRef(t *testing.T) {
	g, doc := subtitleGraph(t)
	_, rep := doc.MatchAnchors(g, 2, nil, 100)
	found := false
	for _, f := range rep.Faults {
		if f.Kind == fault.KindMissingAnchor && strings.Contains(f.Detail, "line-1") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing anchor not reported: %+v", rep.Faults)
	}
}
