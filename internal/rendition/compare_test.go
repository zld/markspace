package rendition

import (
	"testing"

	"tsregress/internal/fault"
	"tsregress/internal/mp4probe"
)

func inputs(claimNS int64, declaredNS int64, measuredNS int64, frameNS int64) Inputs {
	mf := &mp4probe.File{Tracks: []mp4probe.Track{{
		Handler: "vide", Timescale: 12800, Duration: uint64(declaredNS) * 12800 / 1e9,
		SegmentDuration: uint64(declaredNS) * 12800 / 1e9,
		SampleDelta:     uint32(frameNS) * 12800 / 1e9, SampleCount: 20,
	}}}
	in := Inputs{
		Manifest: Manifest{FrameRateNum: 25, FrameRateDen: 1, Renditions: []ManifestRendition{{
			Name: "240p", VideoBPS: 200_000,
			Segments: []ManifestSegment{{
				Index: 0, Name: "240p#0", StartNS: 0, ClaimedNS: claimNS, VideoFrames: 20,
			}},
		}}},
		Container: map[string]*mp4probe.File{"240p#0": mf},
	}
	if measuredNS > 0 {
		in.Evidence = map[string]*Evidence{"240p#0": {
			Frames: 20, VideoDurationNS: measuredNS, FramePeriodNS: frameNS,
			FrameHashes: []string{"a", "b", "c"}, Decoded: true,
		}}
	}
	return in
}

func TestWithinToleranceProducesNoIssue(t *testing.T) {
	rep := Compare(inputs(800_000_000, 800_000_000, 800_000_000, 40_000_000), 40_000_000)
	if len(rep.Issues) != 0 {
		t.Fatalf("unexpected issues: %+v", rep.Issues)
	}
	if len(rep.Segments) != 1 || len(rep.Segments[0].Tracks) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	tr := rep.Segments[0].Tracks[0]
	if tr.Track != "video" || tr.DeclaredNS != 800_000_000 || tr.MeasuredNS != 800_000_000 {
		t.Fatalf("track = %+v", tr)
	}
	if tr.ContentHash == "" {
		t.Fatal("content hash missing")
	}
}

func TestDeclaredDurationMismatchIsLocalized(t *testing.T) {
	// Declared 760 ms against a 800 ms claim: a 40 ms disagreement is
	// exactly at the tolerance boundary; 120 ms is clearly beyond it.
	rep := Compare(inputs(800_000_000, 680_000_000, 0, 40_000_000), 40_000_000)
	if len(rep.Issues) != 1 {
		t.Fatalf("issues = %+v", rep.Issues)
	}
	e := rep.Issues[0]
	if e.Code != fault.CodeDurationMismatch || e.Track != "video" {
		t.Fatalf("issue = %+v", e)
	}
	if e.Extra["rendition"] != "240p#0" || e.Extra["track"] != "video" {
		t.Fatalf("issue not localized: %+v", e.Extra)
	}
	if e.Severity != fault.SevWarning || !e.Span.Valid() {
		t.Fatalf("issue metadata = %+v", e)
	}
}

func TestMeasuredDurationPreferredOverDeclared(t *testing.T) {
	// Container says the right thing but decoding says it is short; the
	// measured value is the evidence of record.
	rep := Compare(inputs(800_000_000, 800_000_000, 640_000_000, 40_000_000), 40_000_000)
	if len(rep.Issues) != 1 {
		t.Fatalf("issues = %+v", rep.Issues)
	}
	if rep.Issues[0].Extra["measured_ns"] != "640000000" {
		t.Fatalf("issue = %+v", rep.Issues[0])
	}
}

func TestUnreadableContainerIsAnIssue(t *testing.T) {
	in := inputs(800_000_000, 0, 0, 40_000_000)
	in.Container = map[string]*mp4probe.File{}
	rep := Compare(in, 40_000_000)
	if len(rep.Issues) != 1 || rep.Issues[0].Code != fault.CodeContentMismatch {
		t.Fatalf("issues = %+v", rep.Issues)
	}
}

func TestOverlappingInputEventsAttached(t *testing.T) {
	in := inputs(800_000_000, 800_000_000, 800_000_000, 40_000_000)
	in.Manifest.Renditions[0].Segments = append(in.Manifest.Renditions[0].Segments, ManifestSegment{
		Index: 1, Name: "240p#1", StartNS: 800_000_000, ClaimedNS: 800_000_000,
	})
	in.Container["240p#1"] = in.Container["240p#0"]
	in.Events = []fault.Event{
		{Code: fault.CodePCRWrap, TimeNS: 900_000_000, TimeKnown: true},
		{Code: fault.CodePSICRC, TimeNS: 10_000_000, TimeKnown: true},
	}
	rep := Compare(in, 40_000_000)
	if len(rep.Segments[0].Events) != 1 || rep.Segments[0].Events[0].Code != fault.CodePSICRC {
		t.Fatalf("segment 0 events = %+v", rep.Segments[0].Events)
	}
	if len(rep.Segments[1].Events) != 1 || rep.Segments[1].Events[0].Code != fault.CodePCRWrap {
		t.Fatalf("segment 1 events = %+v", rep.Segments[1].Events)
	}
}

func TestTrackAttributionByPID(t *testing.T) {
	in := inputs(800_000_000, 800_000_000, 800_000_000, 40_000_000)
	in.Tracks = map[string][]int{"video": {256}, "audio": {257}}
	in.Events = []fault.Event{
		{Code: fault.CodeCCGap, Source: fault.SourceCC, PID: 257, PIDKnown: true, TimeNS: 100, TimeKnown: true},
		{Code: fault.CodeCCJump, Source: fault.SourceCC, PID: 256, PIDKnown: true, TimeNS: 200, TimeKnown: true},
		{Code: fault.CodePCRWrap, Source: fault.SourcePCR, PID: 256, PIDKnown: true, TimeNS: 50, TimeKnown: true},
		{Code: fault.CodeRTPGap, Source: fault.SourceRTP, TimeNS: 999, TimeKnown: true}, // no track
	}
	rep := Compare(in, 40_000_000)
	byTrack := map[string]TrackAttribute{}
	for _, a := range rep.Affected {
		byTrack[a.Track] = a
	}
	video, ok := byTrack["video"]
	if !ok {
		t.Fatalf("video not attributed: %+v", rep.Affected)
	}
	// Video sees its own CC jump and the PCR wrap; the RTP gap is not
	// attributable and must not appear.
	if video.Count != 2 || video.FromNS != 50 || video.ToNS != 200 {
		t.Fatalf("video band = %+v", video)
	}
	if len(video.Codes) != 2 {
		t.Fatalf("video codes = %v", video.Codes)
	}
	audio, ok := byTrack["audio"]
	if !ok || audio.Count != 2 { // CC gap plus the PCR wrap
		t.Fatalf("audio band = %+v", audio)
	}
}

func TestIssuesEmptyIsNotNil(t *testing.T) {
	rep := Compare(inputs(800_000_000, 800_000_000, 800_000_000, 40_000_000), 40_000_000)
	if rep.Issues == nil {
		t.Fatal("issues should serialize as [] not null")
	}
}

func TestManifestHashVerifiedAgainstContent(t *testing.T) {
	in := inputs(800_000_000, 800_000_000, 800_000_000, 40_000_000)
	in.Manifest.Renditions[0].Segments[0].Hash = "claimed-abc"
	in.ActualHash = map[string]string{"240p#0": "actual-xyz"}
	rep := Compare(in, 40_000_000)
	found := false
	for _, e := range rep.Issues {
		if e.Code == fault.CodeContentMismatch && e.Track == "segment" {
			found = true
			if e.Extra["claimed"] != "claimed-abc" || e.Extra["actual"] != "actual-xyz" {
				t.Fatalf("issue extra = %+v", e.Extra)
			}
		}
	}
	if !found {
		t.Fatalf("content mismatch not reported: %+v", rep.Issues)
	}

	// Matching hashes produce no issue.
	in.ActualHash["240p#0"] = "claimed-abc"
	rep = Compare(in, 40_000_000)
	for _, e := range rep.Issues {
		if e.Code == fault.CodeContentMismatch {
			t.Fatalf("false content mismatch: %+v", e)
		}
	}
}

func TestCumulativeStartBiasDetected(t *testing.T) {
	// Four 800 ms fragments where the second decodes 120 ms short. The
	// manifest still places fragment 2 at 1600 ms, but cumulative media
	// puts it at 1480 ms: a locatable bias of -120 ms, beyond one frame.
	in := Inputs{
		Manifest: Manifest{FrameRateNum: 25, FrameRateDen: 1, Renditions: []ManifestRendition{{
			Name: "240p",
			Segments: []ManifestSegment{
				{Index: 0, Name: "240p#0", StartNS: 0, ClaimedNS: 800_000_000},
				{Index: 1, Name: "240p#1", StartNS: 800_000_000, ClaimedNS: 800_000_000},
				{Index: 2, Name: "240p#2", StartNS: 1600_000_000, ClaimedNS: 800_000_000},
			},
		}}},
		Container: map[string]*mp4probe.File{},
		Evidence:  map[string]*Evidence{},
	}
	for _, kv := range []struct {
		key string
		dur int64
	}{
		{"240p#0", 800_000_000},
		{"240p#1", 680_000_000},
		{"240p#2", 800_000_000},
	} {
		mf := &mp4probe.File{Tracks: []mp4probe.Track{{
			Handler: "vide", Timescale: 12800, SampleDelta: 512, SampleCount: 20,
			SegmentDuration: uint64(kv.dur) * 12800 / 1e9,
		}}}
		in.Container[kv.key] = mf
		in.Evidence[kv.key] = &Evidence{
			Frames: 20, VideoDurationNS: kv.dur, FramePeriodNS: 40_000_000,
			Decoded: true, FrameHashes: []string{"h"},
		}
		// Declared duration matches measured so only the bias can fire.
	}
	rep := Compare(in, 40_000_000)
	var bias *fault.Event
	for i := range rep.Issues {
		if rep.Issues[i].Code == fault.CodeTimingBias {
			bias = &rep.Issues[i]
		}
	}
	if bias == nil {
		t.Fatalf("no timing bias reported: %+v", rep.Issues)
	}
	if bias.Extra["rendition"] != "240p#2" || bias.Extra["start_bias_ns"] != "-120000000" {
		t.Fatalf("bias = %+v", bias.Extra)
	}
}
