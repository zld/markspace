package verify

import (
	"testing"

	"avcheck/internal/fixture"
	"avcheck/internal/fragment"
	"avcheck/internal/manifest"
)

func makeGroup(t *testing.T, corrupt bool, name string) Group {
	t.Helper()
	spec := fixture.Spec{
		Name:          name,
		FragmentCount: 4,
		CorruptMdat:   corrupt,
		Tracks: []fixture.Track{
			{ID: 1, Timescale: 90000, Handler: "vide", Width: 320, Height: 180,
				Color:          &fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1},
				SampleDuration: 3000, SampleSize: 90, SyncEvery: 2, SamplesPerFragment: 2},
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
	m, err := manifest.Build([]manifest.Input{{Name: name, Data: data, Segment: seg}})
	if err != nil {
		t.Fatal(err)
	}
	m.Group = "g"
	in := manifest.Input{Name: name, Data: data, Segment: seg}
	_ = res
	return Group{Manifest: m, Inputs: []manifest.Input{in}}
}

func TestRunHealthyGroup(t *testing.T) {
	g := makeGroup(t, false, "healthy")
	rep, err := Run([]Group{g}, Expected{"healthy": 4})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK {
		t.Fatalf("failures %+v", rep.Failures)
	}
	if rep.RoundtripRate != 1 || rep.KeyframeHitRate != 1 || rep.SegmentSHA256Match != 1 {
		t.Fatalf("rates %+v", rep)
	}
	if rep.RecoveredFragments != 4 {
		t.Fatalf("recovered = %d", rep.RecoveredFragments)
	}
	if !rep.Groups[0].ManifestStable {
		t.Fatal("manifest not stable")
	}
}

func TestRunCorruptGroupIsolatesAndRecovers(t *testing.T) {
	g := makeGroup(t, true, "damaged")
	rep, err := Run([]Group{g}, Expected{"damaged": 3})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK {
		t.Fatalf("failures %+v", rep.Failures)
	}
	if rep.RecoveredFragments != 3 {
		t.Fatalf("recovered = %d, want 3", rep.RecoveredFragments)
	}
	if rep.Groups[0].CorruptFragments == 0 {
		t.Fatal("corrupt fragment not counted")
	}
}

func TestRunFlagsGeneratorMismatch(t *testing.T) {
	g := makeGroup(t, false, "healthy")
	rep, err := Run([]Group{g}, Expected{"healthy": 99})
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("generator mismatch was not flagged")
	}
}

func TestRunDetectsTamperedHash(t *testing.T) {
	g := makeGroup(t, false, "healthy")
	// Flip one byte inside the first segment's byte range and keep the
	// manifest, so the stored hash no longer matches the input.
	seg := g.Manifest.Segments[0]
	br := seg.ByteRanges["healthy"]
	g.Inputs[0].Data[br.Start+1] ^= 0xff
	rep, err := Run([]Group{g}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep.SegmentSHA256Match >= 1 {
		t.Fatalf("tampered bytes not detected: %+v", rep.Groups[0])
	}
	if rep.OK {
		t.Fatal("tampered manifest reported ok")
	}
}

func TestRunEmpty(t *testing.T) {
	if _, err := Run(nil, nil); err == nil {
		t.Fatal("empty run accepted")
	}
}
