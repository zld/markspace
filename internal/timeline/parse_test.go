package timeline

import (
	"testing"

	"github.com/pion/rtp"

	"relayctl/internal/clock"
	"relayctl/internal/fault"
	"relayctl/internal/samplemedia"
)

func TestParseHappyPath(t *testing.T) {
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	tl, err := Parse(streams, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tl.Tracks) != 2 {
		t.Fatalf("tracks = %d", len(tl.Tracks))
	}
	for _, tr := range tl.Tracks {
		if len(tr.Clips) != 3 {
			t.Fatalf("track %d clips = %d", tr.ID, len(tr.Clips))
		}
		for i, c := range tr.Clips {
			if c.DurationNanos().Sign() <= 0 {
				t.Fatalf("non-positive duration on clip %d", i)
			}
			if c.EndNanos.Cmp(c.StartNanos) <= 0 {
				t.Fatal("clip interval must be half-open and increasing")
			}
			// Half-open: clip i end equals clip i+1 start.
			if i+1 < len(tr.Clips) && c.EndTick != tr.Clips[i+1].StartTick {
				t.Fatal("adjacent clips are not contiguous on the tick axis")
			}
			if c.PacketCount != 3 {
				t.Fatalf("packet count = %d", c.PacketCount)
			}
		}
		// 9000 ticks at 90 kHz is exactly 100 ms.
		want := clock.Fraction{Num: 100_000_000, Den: 1}
		if tr.Clips[0].DurationNanos().Cmp(want) != 0 {
			t.Fatalf("first clip duration = %s, want 100ms", tr.Clips[0].DurationNanos())
		}
	}
	if len(tl.Transitions) != 1 {
		t.Fatalf("transitions = %d", len(tl.Transitions))
	}
	tr := tl.Transitions[0]
	if tr.SourceTrack != 1 || tr.DestTrack != 2 {
		t.Fatalf("transition tracks wrong: %d->%d", tr.SourceTrack, tr.DestTrack)
	}
	if tr.DurationNanos.Cmp(clock.Fraction{Num: 20_000_000, Den: 1}) != 0 {
		t.Fatalf("transition duration = %s, want 20ms", tr.DurationNanos)
	}
}

func TestParseClipOutOfRange(t *testing.T) {
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	// Bound the first track before the second clip's start.
	guides := []ClipGuide{{TrackID: 1, MaxEndTick: uint64(streams[0].ClipTick[1])}}
	_, err := Parse(streams, guides)
	if !fault.Is(err, fault.CodeClipOutOfRange) {
		t.Fatalf("want CLIP_OUT_OF_RANGE, got %v", err)
	}
	fe := fault.As(err)
	if fe.Loc.Track != 1 || fe.Loc.Packet <= 0 {
		t.Fatalf("source location missing: %+v", fe.Loc)
	}
}

func TestParseUnterminatedClip(t *testing.T) {
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	// Drop the marker on the last media packet of track 0.
	for _, p := range streams[0].Packets {
		if p.PayloadType == samplemedia.PTMedia {
			p.Marker = false
		}
	}
	_, err := Parse(streams, nil)
	if !fault.Is(err, fault.CodeMalformedRTP) {
		t.Fatalf("want MALFORMED_RTP, got %v", err)
	}
}

func TestParseNegativeDuration(t *testing.T) {
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	// Collapse every timestamp of one clip to the same value and remove the
	// +1 fallback span by forcing a 32-bit wraparound end tick.
	streams[0].Packets[0].Timestamp = 0xFFFFFFFF
	streams[0].Packets[1].Timestamp = 0xFFFFFFFF
	streams[0].Packets[2].Timestamp = 0xFFFFFFFF
	_, err := Parse(streams, nil)
	if !fault.Is(err, fault.CodeNegativeDuration) && !fault.Is(err, fault.CodeUnconvertibleTS) {
		t.Fatalf("want negative-duration/unconvertible fault, got %v", err)
	}
}

func TestParseTransitionZeroDuration(t *testing.T) {
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	for _, p := range streams[1].Packets {
		if p.PayloadType == samplemedia.PTTransition {
			p.Payload[12] = 0
			p.Payload[13] = 0
			p.Payload[14] = 0
			p.Payload[15] = 0
		}
	}
	_, err := Parse(streams, nil)
	if !fault.Is(err, fault.CodeNegativeDuration) {
		t.Fatalf("want NEGATIVE_DURATION for zero transition, got %v", err)
	}
}

func TestParseMalformedTransition(t *testing.T) {
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	for _, p := range streams[1].Packets {
		if p.PayloadType == samplemedia.PTTransition {
			p.Payload = p.Payload[:6] // too short for magic + fields
		}
	}
	_, err := Parse(streams, nil)
	if !fault.Is(err, fault.CodeMalformedRTP) {
		t.Fatalf("want MALFORMED_RTP, got %v", err)
	}
	if fault.As(err).Loc.Packet < 0 {
		t.Fatal("packet index missing")
	}
}

func TestParseRejectsForeignSSRC(t *testing.T) {
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	streams[0].Packets[1] = &rtp.Packet{
		Header:  rtp.Header{SSRC: 0xDEAD, Marker: false, PayloadType: samplemedia.PTMedia},
		Payload: []byte{1, 0},
	}
	_, err := Parse(streams, nil)
	if !fault.Is(err, fault.CodeMalformedRTP) {
		t.Fatalf("want MALFORMED_RTP, got %v", err)
	}
}
