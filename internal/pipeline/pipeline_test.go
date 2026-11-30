package pipeline

import (
	"bytes"
	"path/filepath"
	"testing"

	"mediakernel/internal/fault"
	"mediakernel/internal/rtpin"
	"mediakernel/internal/synth"
)

func fixtureObject(t *testing.T) []byte {
	t.Helper()
	video := synth.TrackSpec{
		ID: 1, Handler: [4]byte{'v', 'i', 'd', 'e'}, Timescale: 1000,
		Samples: []synth.SampleSpec{
			{Delta: 1000, Body: []byte("video-frame-000")},
			{Delta: 1000, Body: []byte("video-frame-001")},
			{Delta: 1000, Body: []byte("video-frame-002")},
			{Delta: 1000, Body: []byte("video-frame-003")},
			{Delta: 1000, Body: []byte("video-frame-004")},
			{Delta: 1000, Body: []byte("video-frame-005")},
			{Delta: 1000, Body: []byte("video-frame-006")},
			{Delta: 1000, Body: []byte("video-frame-007")},
		},
		Keyframes: []uint32{1, 5},
	}
	audio := synth.TrackSpec{
		ID: 2, Handler: [4]byte{'s', 'o', 'u', 'n'}, Timescale: 4000,
		Samples: []synth.SampleSpec{
			{Delta: 4000, Body: []byte("audio-0")},
			{Delta: 4000, Body: []byte("audio-1")},
			{Delta: 4000, Body: []byte("audio-2")},
			{Delta: 4000, Body: []byte("audio-3")},
			{Delta: 4000, Body: []byte("audio-4")},
			{Delta: 4000, Body: []byte("audio-5")},
			{Delta: 4000, Body: []byte("audio-6")},
			{Delta: 4000, Body: []byte("audio-7")},
		},
	}
	object, err := synth.BuildMP4([]synth.TrackSpec{video, audio})
	if err != nil {
		t.Fatal(err)
	}
	return object
}

func testWindow() Window { return Window{StartNum: 1, StartDen: 1, EndNum: 5, EndDen: 1} }

func TestRunDirectObject(t *testing.T) {
	object := fixtureObject(t)
	cfg := Config{Object: object, Window: testWindow()}
	rep, err := Run(cfg, filepath.Join(t.TempDir(), "state"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if rep.TrackCount != 2 || rep.IndexEntries != 16 {
		t.Fatalf("counts: tracks=%d entries=%d", rep.TrackCount, rep.IndexEntries)
	}
	// Window [1s,5s): video samples 2..5 (4), audio samples 2..5 (4).
	if rep.SamplesRead != 8 {
		t.Fatalf("samples = %d, want 8", rep.SamplesRead)
	}
	if len(rep.SHA256) != 64 {
		t.Fatalf("sha256 = %q", rep.SHA256)
	}
}

func TestRunViaTraceReassembly(t *testing.T) {
	object := fixtureObject(t)
	var trace bytes.Buffer
	if err := synth.BuildTrace(object, synth.TraceSpec{
		SSRC: 1, ClockRate: 90000, PayloadMTU: 64, ArrivalGap: 1_000_000,
	}, permutation, []int{2, 4}, &trace); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(Config{Trace: trace.Bytes(), Object: object, Window: testWindow()},
		filepath.Join(t.TempDir(), "state"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if rep.TrackCount != 2 || rep.SamplesRead != 8 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestRunDeterministicChecksum(t *testing.T) {
	object := fixtureObject(t)
	cfg := Config{Object: object, Window: testWindow()}
	r1, err := Run(cfg, filepath.Join(t.TempDir(), "a"), 1)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := Run(cfg, filepath.Join(t.TempDir(), "b"), 1)
	if err != nil {
		t.Fatal(err)
	}
	if r1.SHA256 != r2.SHA256 {
		t.Fatalf("checksums differ: %s vs %s", r1.SHA256, r2.SHA256)
	}
}

func TestResumeMatchesFullRun(t *testing.T) {
	object := fixtureObject(t)
	cfg := Config{Object: object, Window: testWindow()}
	full, err := Run(cfg, filepath.Join(t.TempDir(), "full"), 1)
	if err != nil {
		t.Fatal(err)
	}
	// Simulated interruption: run three nodes, then reopen and finish.
	stateDir := filepath.Join(t.TempDir(), "resume")
	nodes, err := Build(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s1, err := newPartialScheduler(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s1.Run(nodes[:3], nil); err != nil {
		t.Fatal(err)
	}
	resumed, err := Run(cfg, stateDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.SHA256 != full.SHA256 {
		t.Fatalf("resumed %s != full %s", resumed.SHA256, full.SHA256)
	}
	if resumed.Reused != 3 {
		t.Fatalf("reused nodes = %d, want 3", resumed.Reused)
	}
}

func TestCorruptContainerSurfacesFault(t *testing.T) {
	object := fixtureObject(t)
	bad := append([]byte(nil), object...)
	bad[len(bad)-3] = 0 // truncate mdat content logically by shrinking later
	bad = bad[:len(bad)-3]
	_, err := Run(Config{Object: bad, Window: testWindow()},
		filepath.Join(t.TempDir(), "state"), 1)
	root := fault.Root(err)
	if root == nil {
		t.Fatal("expected fault on truncated container")
	}
	if root.Code != fault.CodeTruncatedContainer {
		t.Fatalf("code = %s, want truncation", root.Code)
	}
	if root.Offset < 0 {
		t.Fatalf("fault must carry byte offset: %+v", root)
	}
}

func TestMissingTraceSegmentReported(t *testing.T) {
	object := fixtureObject(t)
	var trace bytes.Buffer
	if err := synth.BuildTrace(object, synth.TraceSpec{
		SSRC: 1, PayloadMTU: 64, ArrivalGap: 1_000_000,
	}, nil, nil, &trace); err != nil {
		t.Fatal(err)
	}
	// Parse, drop one middle envelope, and rewrite. The remaining offsets
	// leave a real hole rather than fabricated bytes.
	segments, err := rtpin.ReadAll(bytes.NewReader(trace.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if len(segments) < 4 {
		t.Fatalf("need at least 4 envelopes, got %d", len(segments))
	}
	var gapped bytes.Buffer
	tw := rtpin.NewTraceWriter(&gapped)
	for i, seg := range segments {
		if i == 2 {
			continue
		}
		if err := tw.Write(seg.Offset, seg.Arrival, seg.Packet); err != nil {
			t.Fatal(err)
		}
	}
	_, err = Run(Config{Trace: gapped.Bytes(), Window: testWindow()},
		filepath.Join(t.TempDir(), "state"), 1)
	if root := fault.Root(err); root == nil || root.Code != fault.CodeMissingSegment {
		t.Fatalf("want missing segment, got %v", err)
	}
}

// permutation swaps adjacent sequence indices to simulate reordering.
func permutation(n int) []int {
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	for i := 0; i+1 < n; i += 2 {
		order[i], order[i+1] = order[i+1], order[i]
	}
	return order
}
