package media

import (
	"errors"
	"testing"

	"github.com/pion/rtp"
)

func TestRTPClockMapping(t *testing.T) {
	clock, err := NewRTPClock(90000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewRTPClock(0); !errors.Is(err, ErrZeroTimescale) {
		t.Fatal("zero clock rate accepted")
	}
	for i := uint32(0); i < 5; i++ {
		pkt := &rtp.Packet{
			Header:  rtp.Header{SequenceNumber: uint16(100 + i), Timestamp: i * 3000},
			Payload: []byte{1, 2},
		}
		off, err := clock.Observe(pkt)
		if err != nil {
			t.Fatal(err)
		}
		want, _ := ScaleToNanos(int64(i*3000), 90000)
		if off != want {
			t.Fatalf("packet %d offset %d want %d", i, off, want)
		}
	}
	if clock.Packets() != 5 {
		t.Fatal("packet count")
	}

	// Wrap-around: timestamp delta is computed in unsigned arithmetic.
	wrap := &rtp.Packet{Header: rtp.Header{SequenceNumber: 105, Timestamp: 12000}}
	if _, err := clock.Observe(wrap); err != nil {
		t.Fatal(err)
	}

	// A gap in sequence numbers must be rejected.
	gap := &rtp.Packet{Header: rtp.Header{SequenceNumber: 107, Timestamp: 15000}}
	if _, err := clock.Observe(gap); !errors.Is(err, ErrRTPGaps) {
		t.Fatalf("gap not detected: %v", err)
	}
}
