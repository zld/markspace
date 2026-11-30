package samplemedia

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/pion/rtp"
)

func TestBuildMP4Deterministic(t *testing.T) {
	a := BuildMP4(MP4Spec{Seed: 17})
	b := BuildMP4(MP4Spec{Seed: 17})
	if string(a.Bytes) != string(b.Bytes) {
		t.Fatal("same seed must render identical bytes")
	}
	if len(a.TrackID) != 2 || a.TrackID[0] != 1 || a.TrackID[1] != 2 {
		t.Fatalf("track ids = %v", a.TrackID)
	}
	// The recorded layout must agree with the actual header fields.
	for _, bl := range a.Layout {
		if got := binary.BigEndian.Uint32(a.Bytes[bl.Offset : bl.Offset+4]); got != bl.Size {
			t.Fatalf("layout mismatch for %s at %d", bl.Type, bl.Offset)
		}
		if string(a.Bytes[bl.Offset+4:bl.Offset+8]) != bl.Type {
			t.Fatalf("type mismatch at %d", bl.Offset)
		}
	}
	if a.Mdat.Type != "mdat" || a.Mdat.Offset <= 0 {
		t.Fatalf("mdat layout wrong: %+v", a.Mdat)
	}
}

func TestCorruptors(t *testing.T) {
	art := BuildMP4(MP4Spec{Seed: 17, PayloadBytes: 128})

	cut, c := TruncateInsideBox(art, "mdat", 32)
	if c.Kind != "truncated" || c.Offset != int64(len(art.Bytes))-32 {
		t.Fatalf("truncation descriptor wrong: %+v", c)
	}
	if len(cut) != int(c.Offset) {
		t.Fatal("cut file must end exactly at fault offset")
	}

	bad, bc := CorruptBoxLength(art, "mdat")
	if bc.Kind != "bad_length" || bc.Offset != art.Mdat.Offset {
		t.Fatalf("bad-length descriptor wrong: %+v", bc)
	}
	if binary.BigEndian.Uint32(bad[bc.Offset:bc.Offset+4]) <= art.Mdat.Size {
		t.Fatal("length field was not inflated")
	}
}

func TestBuildRTPLayout(t *testing.T) {
	streams := BuildRTP(DefaultRTP(17))
	if len(streams) != 2 {
		t.Fatalf("want 2 tracks, got %d", len(streams))
	}
	media, transitions := 0, 0
	for _, st := range streams {
		if len(st.ClipTick) != 3 {
			t.Fatalf("want 3 clip starts, got %d", len(st.ClipTick))
		}
		for _, p := range st.Packets {
			switch p.PayloadType {
			case PTMedia:
				media++
			case PTTransition:
				transitions++
				if !bytes.Equal(p.Payload[0:4], TransitionMagic[:]) {
					t.Fatal("transition magic missing")
				}
			}
		}
		// Every packet must round-trip through the RTP wire encoding.
		for _, p := range st.Packets {
			raw, err := p.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			var got rtp.Packet
			if err := got.Unmarshal(raw); err != nil {
				t.Fatal(err)
			}
			if got.SSRC != st.SSRC || got.Timestamp != p.Timestamp {
				t.Fatal("rtp round-trip mismatch")
			}
		}
	}
	if media != 2*3*3 || transitions != 1 {
		t.Fatalf("media=%d transitions=%d", media, transitions)
	}
}

func TestMarshalStreamReframes(t *testing.T) {
	streams := BuildRTP(DefaultRTP(17))
	raw := MarshalStream(streams[0])
	if len(raw) == 0 {
		t.Fatal("empty stream")
	}
	n := int(binary.BigEndian.Uint16(raw[0:2]))
	if n <= 12 || 2+n >= len(raw) {
		t.Fatalf("implausible first frame length %d", n)
	}
}
