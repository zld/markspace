package manifest

import (
	"bytes"
	"testing"

	"avcheck/internal/fixture"
	"avcheck/internal/fragment"
)

// buildInputs renders two representations and parses them the way the CLI
// does, so manifest tests exercise the real data path.
func buildInputs(t *testing.T) []Input {
	t.Helper()
	specs := []fixture.Spec{
		{
			Name:          "low",
			FragmentCount: 4,
			Tracks: []fixture.Track{
				{ID: 1, Timescale: 90000, Handler: "vide", Width: 640, Height: 360,
					Color:          &fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1, FullRange: true},
					SampleDuration: 3000, SampleSize: 120, SyncEvery: 2, SamplesPerFragment: 2},
				{ID: 2, Timescale: 48000, Handler: "soun", ChannelCount: 6, SampleRate: 48000,
					ChnlLayout: 3, HasChnl: true, SampleDuration: 1024, SampleSize: 40, SamplesPerFragment: 2},
			},
			SequenceOverrides: map[int]uint32{2: 50},
			TfdtOverrides:     map[[2]uint32]uint64{{3, 1}: 10},
		},
		{
			Name:          "high",
			FragmentCount: 4,
			Tracks: []fixture.Track{
				{ID: 1, Timescale: 90000, Handler: "vide", Width: 1280, Height: 720,
					Color:          &fixture.Color{Primaries: 9, Transfer: 16, Matrix: 9},
					SampleDuration: 3000, SampleSize: 240, SyncEvery: 2, SamplesPerFragment: 2},
				{ID: 2, Timescale: 44100, Handler: "soun", ChannelCount: 2, SampleRate: 44100,
					ChnlLayout: 2, HasChnl: true, SampleDuration: 1024, SampleSize: 40, SamplesPerFragment: 2},
			},
			FragmentColors: []fixture.FragmentColor{
				{Fragment: 1, TrackID: 1, Color: fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1}},
			},
		},
	}
	var inputs []Input
	for _, spec := range specs {
		data, _, err := fixture.Build(spec)
		if err != nil {
			t.Fatalf("fixture: %v", err)
		}
		seg, err := fragment.Parse(data)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		inputs = append(inputs, Input{Name: spec.Name, Data: data, Segment: seg})
	}
	return inputs
}

func TestBuildManifest(t *testing.T) {
	m, err := Build(buildInputs(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Representations) != 2 || m.Representations[0].Name != "high" {
		t.Fatalf("representations %+v", m.Representations)
	}
	if len(m.Segments) == 0 {
		t.Fatal("no segments")
	}
	// Every representation's fragments cover the same video span, so each
	// segment must carry hashes and byte ranges for both inputs.
	if len(m.Segments) != 4 {
		t.Fatalf("segments = %d", len(m.Segments))
	}
	for _, seg := range m.Segments {
		if seg.EndNS > 266666667 {
			t.Fatalf("segment %d runs past the shared media end: %+v", seg.Index, seg)
		}
		if len(seg.Hashes) != 2 {
			t.Fatalf("segment %d hashes = %v", seg.Index, seg.Hashes)
		}
		if len(seg.ByteRanges) != 2 {
			t.Fatalf("segment %d ranges = %v", seg.Index, seg.ByteRanges)
		}
		if len(seg.Sha256) != 64 {
			t.Fatalf("segment %d sha = %q", seg.Index, seg.Sha256)
		}
	}
}

func TestManifestColorConflictAndBaseline(t *testing.T) {
	m, err := Build(buildInputs(t))
	if err != nil {
		t.Fatal(err)
	}
	var high, low Representation
	for _, r := range m.Representations {
		switch r.Name {
		case "high":
			high = r
		case "low":
			low = r
		}
	}
	res := high.Colors.Resolution
	if res.Baseline.Primaries != 9 || res.Baseline.Offset == 0 {
		t.Fatalf("high baseline %+v", res.Baseline)
	}
	if len(res.Conflicts) != 1 || res.Conflicts[0].Conflicting.Primaries != 1 {
		t.Fatalf("high conflicts %+v", res.Conflicts)
	}
	if res.Conflicts[0].Conflicting.Offset == 0 {
		t.Fatal("conflict source offset not recorded")
	}
	if low.Colors.Resolution.Baseline.Primaries != 1 {
		t.Fatalf("low baseline %+v", low.Colors.Resolution.Baseline)
	}
}

func TestManifestAudioNormalization(t *testing.T) {
	m, err := Build(buildInputs(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range m.Representations {
		norm := r.Audio.Normalization
		if norm.TargetRate != 48000 {
			t.Fatalf("%s target rate = %d", r.Name, norm.TargetRate)
		}
		if norm.TargetLayout.Name != "5.1" {
			t.Fatalf("%s target layout = %q", r.Name, norm.TargetLayout.Name)
		}
		if len(norm.Channels) != 6 {
			t.Fatalf("%s channels = %d", r.Name, len(norm.Channels))
		}
		if r.Name == "high" {
			if norm.SourceRate != 44100 || len(norm.Rates) != 1 {
				t.Fatalf("high rate mapping %+v", norm.Rates)
			}
			if norm.Rates[0].Ratio.Num != 160 || norm.Rates[0].Ratio.Den != 147 {
				t.Fatalf("ratio = %+v", norm.Rates[0].Ratio)
			}
			actions := map[string]string{}
			for _, ch := range norm.Channels {
				actions[ch.Speaker] = ch.Action
			}
			if actions["C"] != "silence" || actions["L"] != "remap" {
				t.Fatalf("channel actions %+v", actions)
			}
		}
	}
}

func TestManifestKeepsGapAndFaults(t *testing.T) {
	spec := fixture.Spec{
		Name:          "trunc",
		FragmentCount: 4,
		CorruptMdat:   true,
		Tracks: []fixture.Track{
			{ID: 1, Timescale: 90000, Handler: "vide", Width: 320, Height: 180,
				Color:          &fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1},
				SampleDuration: 3000, SampleSize: 80, SyncEvery: 1, SamplesPerFragment: 2},
			{ID: 2, Timescale: 48000, Handler: "soun", ChannelCount: 2, SampleRate: 48000,
				SampleDuration: 1024, SampleSize: 30, SamplesPerFragment: 2},
		},
	}
	data, res, err := fixture.Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	seg, err := fragment.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	m, err := Build([]Input{{Name: "trunc", Data: data, Segment: seg}})
	if err != nil {
		t.Fatal(err)
	}
	if m.CorruptFragments == 0 || len(m.Faults) == 0 {
		t.Fatalf("faults not preserved: %+v", m.Faults)
	}
	if m.GapCount != 1 || len(m.Gaps) != 1 {
		t.Fatalf("gaps = %+v", m.Gaps)
	}
	g := m.Gaps[0]
	if g.FragmentIndex != 3 || g.EndNS <= g.StartNS {
		t.Fatalf("gap %+v", g)
	}
	if g.Reason != "sample_out_of_range" {
		t.Fatalf("gap reason = %q", g.Reason)
	}
	if res.RecoveredFragments != 3 {
		t.Fatalf("fixture reported %d", res.RecoveredFragments)
	}
}

func TestManifestSequenceGapAndRebaseReported(t *testing.T) {
	m, err := Build(buildInputs(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.SequenceGaps) == 0 {
		t.Fatal("sequence gap from fixture was not reported")
	}
	if len(m.Rebases) == 0 {
		t.Fatal("tfdt regression from fixture was not reported")
	}
	rb := m.Rebases[0]
	if rb.BeforeTicks == rb.AfterTicks {
		t.Fatalf("rebase lost its before/after: %+v", rb)
	}
}

func TestManifestIsByteStable(t *testing.T) {
	inputs := buildInputs(t)
	a, err := Build(inputs)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Build(inputs)
	if err != nil {
		t.Fatal(err)
	}
	ja, errA := a.Marshal()
	jb, errB := b.Marshal()
	if errA != nil || errB != nil {
		t.Fatalf("marshal: %v %v", errA, errB)
	}
	if !bytes.Equal(ja, jb) {
		t.Fatal("manifest output differs across identical builds")
	}
	if !bytes.HasSuffix(ja, []byte("\n")) {
		t.Fatal("manifest has no trailing newline")
	}
}

func TestManifestRejectsBadInput(t *testing.T) {
	if _, err := Build(nil); err == nil {
		t.Fatal("empty input accepted")
	}
	if _, err := Build([]Input{{Name: "x"}}); err == nil {
		t.Fatal("nil segment accepted")
	}
}
