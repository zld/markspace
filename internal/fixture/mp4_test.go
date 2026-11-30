package fixture

import (
	"testing"

	fmp4 "regress/internal/mp4"
)

func TestBuildMediaRoundTrips(t *testing.T) {
	spec := DefaultMedia()
	data, err := BuildMedia(spec)
	if err != nil {
		t.Fatal(err)
	}
	seg, err := fmp4.Parse(data)
	if err != nil {
		t.Fatalf("parse generated media: %v", err)
	}
	if len(seg.Tracks) != 3 {
		t.Fatalf("tracks = %d", len(seg.Tracks))
	}
	if len(seg.Fragments) != 3 {
		t.Fatalf("fragments = %d", len(seg.Fragments))
	}
	// Per-track sample counts and fragment bases.
	for _, id := range []uint32{1, 2, 3} {
		info, ok := seg.Track(id)
		if !ok {
			t.Fatalf("track %d missing", id)
		}
		want := 30
		if info.Kind == fmp4.KindAudio {
			want = 50
		}
		if got := len(seg.Samples[id]); got != want*3 {
			t.Fatalf("track %d samples = %d, want %d", id, got, want*3)
		}
	}
	if seg.Tracks[0].Kind != fmp4.KindVideo || seg.Tracks[0].Width != 1920 {
		t.Fatalf("track 1 = %+v", seg.Tracks[0])
	}
	if seg.Tracks[1].Kind != fmp4.KindAudio || seg.Tracks[1].ChannelCount != 2 || seg.Tracks[1].SampleRate != 48000 {
		t.Fatalf("track 2 = %+v", seg.Tracks[1])
	}
	if c := seg.Tracks[0].Color; c == nil || c.Primaries != 1 || c.Matrix != 1 {
		t.Fatalf("color = %+v", c)
	}
}

func TestBuildMediaKeyframesAndOffsets(t *testing.T) {
	data, err := BuildMedia(DefaultMedia())
	if err != nil {
		t.Fatal(err)
	}
	seg, err := fmp4.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	// Video track 1: one keyframe per fragment (frame 0), three total.
	var kf int
	for _, s := range seg.Samples[1] {
		if s.Keyframe {
			kf++
		}
	}
	if kf != 3 {
		t.Fatalf("video keyframes = %d, want 3", kf)
	}
	// Cues must point at real keyframe samples.
	if len(seg.Cues) == 0 {
		t.Fatal("no cues")
	}
	for _, c := range seg.Cues {
		ok := false
		for _, s := range seg.Samples[c.TrackID] {
			if s.Index == c.SampleIndex && s.Keyframe && s.DecodeTime == c.Time {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("cue %+v does not hit a keyframe", c)
		}
	}
	// Every sample's data offset must be inside the segment.
	for _, s := range seg.Samples[1] {
		if _, err := seg.SampleData(data, s); err != nil {
			t.Fatalf("sample %d: %v", s.Index, err)
		}
	}
	// Fragment base times increase by one fragment duration.
	for i, fr := range seg.Fragments {
		want := uint64(i) * 90000 // 30 frames x 3000 ticks
		if fr.BaseTimes[1] != want {
			t.Fatalf("fragment %d base = %d, want %d", i, fr.BaseTimes[1], want)
		}
		if fr.TrackDuration[1] != 90000 {
			t.Fatalf("fragment %d duration = %d", i, fr.TrackDuration[1])
		}
	}
}

func TestSampleDataBounds(t *testing.T) {
	data, _ := BuildMedia(DefaultMedia())
	seg, _ := fmp4.Parse(data)
	bad := fmp4.Sample{Offset: int64(len(data)) + 10, Size: 4}
	if _, err := seg.SampleData(data, bad); err == nil {
		t.Fatal("expected out-of-range error")
	}
}
