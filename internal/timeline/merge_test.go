package timeline

import (
	"testing"

	"regress/internal"
	ing "regress/internal/rtp"
)

func rate(t *testing.T, num, den int64) core.Rational {
	t.Helper()
	r, err := core.NewRational(num, den)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func mapping(t *testing.T, ssrc uint32, rate core.Rational, originNs int64, rtpTime uint32) ing.ClockMapping {
	t.Helper()
	m, err := ing.Calibrate(ing.SenderInfo{
		SSRC: ssrc, NTPTime: ing.NanosToNTP(originNs), RTPTime: rtpTime,
	}, rate)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func packets(ssrc uint32, rate core.Rational, baseTS uint32, n int, step int64, gapAt int) []ing.Packet {
	var out []ing.Packet
	ts := baseTS
	ext := uint64(100)
	for i := 0; i < n; i++ {
		if i == gapAt {
			ext += 2 // skip two sequence numbers (gap of two packets)
		}
		out = append(out, ing.Packet{
			SSRC: ssrc, Seq: uint16(ext), ExtSeq: ext,
			RTPTS: ts, Offset: int64(i * 10),
		})
		ts += uint32(step)
		ext++
	}
	return out
}

func TestMergeAlignsTracksOnSharedTimeline(t *testing.T) {
	videoRate := rate(t, 90000, 1)
	audioRate := rate(t, 48000, 1)
	// Video origin is 2 seconds later than audio's.
	audioOrigin := int64(1_700_000_000) * 1_000_000_000
	videoOrigin := audioOrigin + 2_000_000_000

	video := TrackInput{
		Name: "video", SSRC: 100, Rate: videoRate,
		Mapping: mapping(t, 100, videoRate, videoOrigin, 0),
		Packets: packets(100, videoRate, 0, 5, 3000, -1), // 30 fps
	}
	audio := TrackInput{
		Name: "audio", SSRC: 200, Rate: audioRate,
		Mapping: mapping(t, 200, audioRate, audioOrigin, 0),
		Packets: packets(200, audioRate, 0, 5, 1024, -1),
	}
	tl, err := Merge([]TrackInput{audio, video})
	if err != nil {
		t.Fatal(err)
	}
	if len(tl.Tracks) != 2 {
		t.Fatalf("tracks = %d", len(tl.Tracks))
	}
	// Sorted by name: audio then video.
	if tl.Tracks[0].Name != "audio" || tl.Tracks[1].Name != "video" {
		t.Fatalf("track order %s,%s", tl.Tracks[0].Name, tl.Tracks[1].Name)
	}
	// Audio starts at 0; video (2s later) starts at 2e9.
	if tl.Tracks[0].Packets[0].Nanos != 0 {
		t.Fatalf("audio first = %d", tl.Tracks[0].Packets[0].Nanos)
	}
	if tl.Tracks[1].Packets[0].Nanos != 2_000_000_000 {
		t.Fatalf("video first = %d, want 2e9", tl.Tracks[1].Packets[0].Nanos)
	}
	// Frame duration: 3000/90000 s = 33.333 ms.
	if d := tl.Tracks[1].Packets[0].Duration; d != 33_333_333 {
		t.Fatalf("video duration = %d", d)
	}
	if tl.Duration <= 2_000_000_000 {
		t.Fatalf("timeline duration = %d", tl.Duration)
	}
}

func TestMergeRejectsMissingMapping(t *testing.T) {
	videoRate := rate(t, 90000, 1)
	_, err := Merge([]TrackInput{{
		Name: "video", SSRC: 1, Rate: videoRate,
		Packets: packets(1, videoRate, 0, 2, 3000, -1),
	}})
	if core.CodeOf(err) != core.CodeRTCPUnassociated {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeRTCPUnassociated)
	}
}

func TestMergeRejectsClockMismatch(t *testing.T) {
	rtpRate := rate(t, 90000, 1)
	wrongRate := rate(t, 48000, 1)
	_, err := Merge([]TrackInput{{
		Name: "video", SSRC: 1, Rate: rtpRate,
		Mapping: mapping(t, 1, wrongRate, 1_700_000_000_000_000_000, 0),
		Packets: packets(1, rtpRate, 0, 2, 3000, -1),
	}})
	if core.CodeOf(err) != core.CodeTimebaseInvalid {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeTimebaseInvalid)
	}
}

func TestMergeRejectsBackwardsTimestamps(t *testing.T) {
	r := rate(t, 90000, 1)
	ps := packets(1, r, 90000, 3, 3000, -1)
	ps[2].RTPTS = 0 // maps before the earlier packets
	_, err := Merge([]TrackInput{{
		Name: "v", SSRC: 1, Rate: r,
		Mapping: mapping(t, 1, r, 1_700_000_000_000_000_000, 90000),
		Packets: ps,
	}})
	if core.CodeOf(err) != core.CodeTimebaseInvalid {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeTimebaseInvalid)
	}
}

func TestMergeProjectsGapsToTime(t *testing.T) {
	r := rate(t, 90000, 1)
	ps := packets(1, r, 0, 4, 3000, 2) // gap before index 2: seq skips 2,3
	// Reorderer-style gap: 2 missing packets between the second and third
	// received packets (ext seq 101 -> 104).
	gaps := []ing.Gap{{SSRC: 1, Start: 102, End: 103}}
	tl, err := Merge([]TrackInput{{
		Name: "v", SSRC: 1, Rate: r,
		Mapping: mapping(t, 1, r, 1_700_000_000_000_000_000, 0),
		Packets: ps, Gaps: gaps,
	}})
	if err != nil {
		t.Fatal(err)
	}
	tt := tl.Tracks[0]
	if len(tt.Gaps) != 1 {
		t.Fatalf("gaps = %+v", tt.Gaps)
	}
	g := tt.Gaps[0]
	if g.Packets != 2 {
		t.Fatalf("gap packets = %d", g.Packets)
	}
	// The gap spans one frame duration between the surrounding packets.
	if g.StartNanos != 33_333_333 || g.EndNanos != 66_666_667 {
		t.Fatalf("gap time = %d..%d", g.StartNanos, g.EndNanos)
	}
}

func TestMergeEmpty(t *testing.T) {
	tl, err := Merge(nil)
	if err != nil || len(tl.Tracks) != 0 {
		t.Fatalf("empty merge = %+v, %v", tl, err)
	}
}
