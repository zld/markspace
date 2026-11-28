package bitstream

import (
	"testing"

	"mediasync/internal/timeline"
)

func TestBuildH264DeterministicAndScannable(t *testing.T) {
	a := BuildH264(17, 20, 5)
	b := BuildH264(17, 20, 5)
	if string(a) != string(b) {
		t.Fatal("generator is not deterministic")
	}
	if string(a) == string(BuildH264(18, 20, 5)) {
		t.Fatal("different seeds must produce different streams")
	}
	res, err := Scan(CodecH264, a, int64(len(a)))
	if err != nil {
		t.Fatal(err)
	}
	if res.Frames != 20 || res.Keyframes != 4 {
		t.Fatalf("frames=%d keys=%d, want 20/4", res.Frames, res.Keyframes)
	}
	if res.Faults.HasErrors() {
		t.Fatalf("generated stream has faults: %+v", res.Faults.Faults)
	}
}

func TestBuildH265AndAV1Scannable(t *testing.T) {
	h265 := BuildH265(5, 12, 4)
	res, _ := Scan(CodecH265, h265, int64(len(h265)))
	if res.Frames != 12 || res.Keyframes != 3 {
		t.Fatalf("h265 frames=%d keys=%d", res.Frames, res.Keyframes)
	}
	av1 := BuildAV1(5, 12, 4)
	res, _ = Scan(CodecAV1, av1, int64(len(av1)))
	if res.Frames != 12 || res.Keyframes != 3 {
		t.Fatalf("av1 frames=%d keys=%d faults=%+v", res.Frames, res.Keyframes, res.Faults.Faults)
	}
}

func TestPacketizeAndTrackRTP(t *testing.T) {
	payload := make([]byte, 1600)
	for i := range payload {
		payload[i] = byte(i)
	}
	packets, err := PacketizeRTP(payload, 0x1234, 111, 90000, 50, 400)
	if err != nil {
		t.Fatal(err)
	}
	if len(packets) != 4 {
		t.Fatalf("packets = %d", len(packets))
	}
	tracker := timeline.NewTimestampTracker(2, timeline.MustRational(90000, 1))
	var last int64
	for i, buf := range packets {
		p, f := ParseRTP(buf)
		if f != nil {
			t.Fatalf("packet %d malformed: %v", i, f)
		}
		obs, tf := tracker.Observe(RTPTimestampU32(p))
		if tf != nil {
			t.Fatalf("packet %d timestamp fault: %v", i, tf)
		}
		if obs.Value <= last && i > 0 {
			t.Fatalf("timestamps not increasing at packet %d", i)
		}
		last = obs.Value
	}
	if last != 3*1800 {
		t.Fatalf("final timestamp = %d", last)
	}
	if _, f := ParseRTP([]byte{0x80}); f == nil {
		t.Fatal("short RTP packet must be reported")
	}
}
