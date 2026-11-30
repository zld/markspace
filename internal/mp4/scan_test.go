package mp4

import (
	"bytes"
	"testing"

	"rtrepair/internal/clock"
	merrors "rtrepair/internal/errors"
)

func normalSpec() TraceSpec {
	return TraceSpec{
		TrackID:   1,
		Timescale: 48000,
		Handler:   "soun",
		Fragments: []FragmentSpec{
			{Sequence: 1, BaseTime: 0, Samples: []SampleSpec{
				{Duration: 960, Size: 4, Keyframe: true, Payload: []byte{0x78, 1, 2, 3}},
				{Duration: 960, Size: 4, Keyframe: false, Payload: []byte{4, 5, 6, 7}},
			}},
			{Sequence: 2, BaseTime: 1920, Samples: []SampleSpec{
				{Duration: 960, Size: 5, Keyframe: true, Payload: []byte{0x78, 9, 9, 9, 9}},
			}},
		},
	}
}

func TestScanValidFragmentedTrace(t *testing.T) {
	var buf bytes.Buffer
	seeker := NewWriteSeeker(&buf)
	if err := WriteFragmented(seeker, normalSpec()); err != nil {
		t.Fatalf("write: %v", err)
	}

	scan, err := ScanTrace(bytes.NewReader(buf.Bytes()), "trace.mp4")
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(scan.Problems) != 0 {
		t.Fatalf("unexpected problems: %+v", scan.Problems)
	}
	if len(scan.Tracks) != 1 {
		t.Fatalf("tracks = %d", len(scan.Tracks))
	}
	tk := scan.Tracks[0]
	if tk.ID != 1 || tk.Timescale != 48000 || tk.Handler != "soun" {
		t.Fatalf("track = %+v", tk)
	}
	if len(scan.Fragments) != 2 {
		t.Fatalf("fragments = %d", len(scan.Fragments))
	}
	f0 := scan.Fragments[0]
	if f0.Sequence != 1 || f0.TrackID != 1 || f0.BaseTime != 0 || f0.Samples != 2 {
		t.Fatalf("fragment0 = %+v", f0)
	}
	if f0.Start.Cmp(clock.Zero()) != 0 || f0.Duration.Cmp(clock.New(1920, 48000)) != 0 {
		t.Fatalf("fragment0 time = %s / %s", f0.Start, f0.Duration)
	}
	if len(f0.KeyframeSamples) != 1 || f0.KeyframeSamples[0] != 0 {
		t.Fatalf("keyframes = %v", f0.KeyframeSamples)
	}
	if f0.MoofOffset < 0 || f0.PayloadOffset != f0.MoofOffset+int64(moofSize(2))+8 {
		t.Fatalf("payload offset = %d, moof = %d", f0.PayloadOffset, f0.MoofOffset)
	}
	if f0.PayloadSize != 8 {
		t.Fatalf("payload size = %d", f0.PayloadSize)
	}
}

func TestScanPreservesValidFragmentsOnCorruption(t *testing.T) {
	// Zero-duration sample: the fragment must be rejected with track/offset,
	// while subsequent valid fragments survive.
	spec := TraceSpec{
		TrackID: 1, Timescale: 48000, Handler: "soun",
		Fragments: []FragmentSpec{
			{Sequence: 1, BaseTime: 0, Samples: []SampleSpec{
				{Duration: 0, Size: 4, Keyframe: true, Payload: []byte{1, 2, 3, 4}},
			}},
			{Sequence: 2, BaseTime: 960, Samples: []SampleSpec{
				{Duration: 960, Size: 4, Keyframe: true, Payload: []byte{5, 6, 7, 8}},
			}},
		},
	}
	var buf bytes.Buffer
	if err := WriteFragmented(NewWriteSeeker(&buf), spec); err != nil {
		t.Fatalf("write: %v", err)
	}
	scan, err := ScanTrace(bytes.NewReader(buf.Bytes()), "trace.mp4")
	if err != nil {
		t.Fatalf("scan returned hard error: %v", err)
	}
	if len(scan.Fragments) != 1 || scan.Fragments[0].Sequence != 2 {
		t.Fatalf("valid fragment not preserved: %+v", scan.Fragments)
	}
	if len(scan.Problems) != 1 {
		t.Fatalf("problems = %+v", scan.Problems)
	}
	p := scan.Problems[0]
	if p.Reason != merrors.ReasonInvalidSample || p.Stage != merrors.StageMP4 || p.Offset < 0 {
		t.Fatalf("problem lacks track/offset traceability: %+v", p)
	}
}

func TestScanInitOnlyTraceIsClean(t *testing.T) {
	// An init segment (moov, no fragments) scans clean and yields no fragment.
	empty := TraceSpec{TrackID: 3, Timescale: 8000, Handler: "soun"}
	var eb bytes.Buffer
	if err := WriteFragmented(NewWriteSeeker(&eb), empty); err != nil {
		t.Fatalf("write empty: %v", err)
	}
	scan, err := ScanTrace(bytes.NewReader(eb.Bytes()), "trace.mp4")
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(scan.Fragments) != 0 {
		t.Fatal("no fragments expected in an init-only trace")
	}
	if len(scan.Problems) != 0 {
		t.Fatalf("init-only trace should be clean: %+v", scan.Problems)
	}
	if len(scan.Tracks) != 1 || scan.Tracks[0].ID != 3 || scan.Tracks[0].Timescale != 8000 {
		t.Fatalf("track = %+v", scan.Tracks)
	}
}

func TestRoundTripDeterministic(t *testing.T) {
	first := func() []Fragment {
		var buf bytes.Buffer
		if err := WriteFragmented(NewWriteSeeker(&buf), normalSpec()); err != nil {
			t.Fatal(err)
		}
		scan, err := ScanTrace(bytes.NewReader(buf.Bytes()), "trace.mp4")
		if err != nil {
			t.Fatal(err)
		}
		return scan.Fragments
	}
	a, b := first(), first()
	if len(a) != len(b) {
		t.Fatal("fragment count differs across runs")
	}
	for i := range a {
		if a[i].BaseTime != b[i].BaseTime || a[i].Start.Cmp(b[i].Start) != 0 ||
			a[i].Duration.Cmp(b[i].Duration) != 0 || a[i].MoofOffset != b[i].MoofOffset {
			t.Fatalf("fragment %d not deterministic", i)
		}
	}
}
