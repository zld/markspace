package ingest

import (
	"io"
	"strings"
	"testing"

	"github.com/pion/rtp"

	"rtrepair/internal/model"
)

func sampleRTP(seq uint16, ts uint32) []byte {
	p := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seq, Timestamp: ts, SSRC: 7},
		Payload: []byte{0x78, 0x01, 0x02},
	}
	raw, err := p.Marshal()
	if err != nil {
		panic(err)
	}
	return raw
}

func TestRoundTripAndOffsets(t *testing.T) {
	var sb strings.Builder
	l1 := EncodePacket("src-a", 48000, model.CodecOpus, sampleRTP(1, 1000))
	l2 := EncodeBoundary(model.KindSourceSwitch, "src-b")
	l3 := EncodePacket("src-b", 48000, model.CodecOpus, sampleRTP(2, 5000))
	sb.WriteString(l1 + "\n" + l2 + "\n" + l3 + "\n")

	r := NewReader(strings.NewReader(sb.String()), "events.log")
	var evs []*model.Event
	for {
		ev, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		evs = append(evs, ev)
	}
	if len(evs) != 3 {
		t.Fatalf("got %d events", len(evs))
	}
	if evs[0].Packet.Header.SequenceNumber != 1 || evs[0].Offset != 0 {
		t.Fatal("first packet fields/offset wrong")
	}
	wantOff2 := int64(len(l1) + 1)
	if evs[1].Kind != model.KindSourceSwitch || evs[1].Offset != wantOff2 {
		t.Fatalf("boundary offset = %d want %d", evs[1].Offset, wantOff2)
	}
	if evs[2].Packet.Source != "src-b" || evs[2].Packet.ClockRate != 48000 {
		t.Fatal("second packet metadata wrong")
	}
}

func TestBadChecksumAndGarbageAreRecoverable(t *testing.T) {
	good := EncodePacket("s", 48000, model.CodecOpus, sampleRTP(9, 100))
	// flip a checksum hex digit
	bad := good[:len(good)-1] + "0"
	junk := "this is not a record at all"
	next := EncodePacket("s", 48000, model.CodecOpus, sampleRTP(10, 200))
	log := strings.Join([]string{good, bad, junk, next}, "\n")

	evs, problems := ReadAll(NewReader(strings.NewReader(log), "events.log"))
	if len(evs) != 2 {
		t.Fatalf("valid events = %d, want 2", len(evs))
	}
	if len(problems) != 2 {
		t.Fatalf("problems = %d, want 2", len(problems))
	}
	for _, p := range problems {
		if p.Error() == "" {
			t.Fatal("empty structured error")
		}
	}
}

func TestCommentsAndBlankLines(t *testing.T) {
	line := EncodePacket("s", 44100, model.CodecAAC, sampleRTP(3, 0))
	log := "# header comment\n\n" + line + "\n\n"
	evs, problems := ReadAll(NewReader(strings.NewReader(log), "events.log"))
	if len(evs) != 1 || len(problems) != 0 {
		t.Fatalf("events=%d problems=%d", len(evs), len(problems))
	}
	if evs[0].Packet.Codec != model.CodecAAC {
		t.Fatal("codec not preserved")
	}
}
