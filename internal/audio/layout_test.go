package audio

import (
	"testing"

	"mediapack/internal/ingest"
)

func audioTrack(id uint32, layout string, rate uint32) *ingest.TrackMeta {
	return &ingest.TrackMeta{
		TrackID: id, Kind: ingest.KindAudio,
		Layout:     &ingest.Field[string]{Value: layout, Source: "test"},
		SampleRate: &ingest.Field[uint32]{Value: rate, Source: "test"},
	}
}

func TestNormalizeMixedRates(t *testing.T) {
	r := Normalize([]*ingest.TrackMeta{
		audioTrack(1, "stereo", 48000),
		audioTrack(2, "5.1", 44100),
		audioTrack(3, "mono", 32000),
	})
	if len(r.Tracks) != 3 {
		t.Fatalf("stats = %d, want 3", len(r.Tracks))
	}
	for _, st := range r.Tracks {
		if st.Status != StatusOK {
			t.Fatalf("track %d failed: %s", st.TrackID, st.Error)
		}
		if st.RateOut != TargetRate || st.LayoutOut != TargetLayout {
			t.Fatalf("track %d not normalized: %+v", st.TrackID, st)
		}
	}
	if r.Tracks[1].ChannelsIn != 6 || r.Tracks[1].ChannelsOut != 2 {
		t.Fatalf("5.1 downmix stats: %+v", r.Tracks[1])
	}
}

func TestNormalizeUnsupportedLayoutFailsTrackOnly(t *testing.T) {
	r := Normalize([]*ingest.TrackMeta{
		audioTrack(1, "22.2", 48000),
		audioTrack(2, "stereo", 44100),
	})
	if r.Tracks[0].Status != StatusFailed {
		t.Fatalf("want failed track: %+v", r.Tracks[0])
	}
	if r.Tracks[1].Status != StatusOK {
		t.Fatalf("other track must continue: %+v", r.Tracks[1])
	}
}
