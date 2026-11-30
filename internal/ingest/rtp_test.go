package ingest

import "testing"

func rtpFrames(t *testing.T, seqs []uint16) [][]byte {
	t.Helper()
	frames := make([][]byte, len(seqs))
	for i, seq := range seqs {
		pkt, err := MarshalRTP(seq, uint32(i)*3000, 0xdeadbeef, []byte{1, 2, 3, 4})
		if err != nil {
			t.Fatal(err)
		}
		frames[i] = WriteRTPFrame(pkt)
	}
	return frames
}

func TestParseRTPHappyPath(t *testing.T) {
	stream := WriteRTPStream(rtpFrames(t, []uint16{10, 11, 12})...)
	res, err := ParseRTP(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 3 || len(res.Damage) != 0 {
		t.Fatalf("records=%d damage=%v", len(res.Records), res.Damage)
	}
	if res.Records[0].Seq != 10 || res.Records[1].TS != 3000 || res.Records[2].SSRC != 0xdeadbeef {
		t.Fatalf("rtp fields wrong: %+v", res.Records)
	}
	if res.Records[0].Index != 0 || res.Records[0].Offset != 4 {
		t.Fatalf("index/offset not retained: %+v", res.Records[0])
	}
}

func TestParseRTPBadPacketRecovers(t *testing.T) {
	good := rtpFrames(t, []uint16{10, 12})
	// Frame claims 20 bytes; the packet advertises 2 CSRC entries (8 bytes)
	// which does not fit, so pion rejects it during unmarshal.
	badPayload := make([]byte, 20)
	badPayload[0] = 0x84 // version 2, CSRC count 4 (needs 28 bytes, only 20)
	badFrame := append([]byte{0, 0, 0, 20}, badPayload...)
	stream := WriteRTPStream(good[0], badFrame, good[1])
	res, err := ParseRTP(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 2 || res.Records[1].Seq != 12 {
		t.Fatalf("recovery failed: rec=%+v", res.Records)
	}
	if len(res.Damage) != 1 || res.Damage[0].Code != CodeBadRTP {
		t.Fatalf("want rtp damage, got %v", res.Damage)
	}
}

func TestParseRTPTruncatedFrame(t *testing.T) {
	good := WriteRTPStream(rtpFrames(t, []uint16{10})...)
	// Length prefix claiming 500 bytes with nothing following.
	bad := []byte{0, 0, 1, 0xf4}
	res, err := ParseRTP(append(good, bad...))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 1 {
		t.Fatalf("good record must survive, got %d", len(res.Records))
	}
	if len(res.Damage) != 1 || res.Damage[0].Code != CodeTruncated {
		t.Fatalf("want truncation, got %v", res.Damage)
	}
}

func TestParseRTPBadLengthResync(t *testing.T) {
	good := rtpFrames(t, []uint16{10})[0]
	after := rtpFrames(t, []uint16{11})[0]
	bad := []byte{0xff, 0xff, 0xff, 0xff}
	stream := append(append(good, bad...), after...)
	res, err := ParseRTP(append(RTPMagic[:], stream...))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 2 {
		t.Fatalf("want recovery to second frame, rec=%+v dmg=%v", res.Records, res.Damage)
	}
}
