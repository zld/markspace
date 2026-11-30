package archive

import (
	"math/rand"
	"testing"
)

// TestScannerNeverReadsOutOfBounds fuzzes truncation lengths and random byte
// corruption, asserting the scanner always terminates and never reports an
// offset or interval outside the input.
func TestScannerNeverReadsOutOfBounds(t *testing.T) {
	base := BuildMedia(7, MediaOptions{Tracks: 2, Clusters: 4, FramesPer: 3, CRCs: true})
	rng := rand.New(rand.NewSource(1))
	for iter := 0; iter < 400; iter++ {
		data := append([]byte(nil), base.Data...)
		switch iter % 3 {
		case 0:
			data = data[:rng.Intn(len(data))+1]
		case 1:
			for i := 0; i < 1+rng.Intn(8); i++ {
				data[rng.Intn(len(data))] ^= byte(1 + rng.Intn(255))
			}
		case 2:
			if len(data) > 2 {
				at := rng.Intn(len(data) - 1)
				data = append(data[:at], data[at+rng.Intn(len(data)-at):]...)
			}
		}
		res := ParseMedia(data, "media")
		ValidateMedia(res)
		for _, a := range res.Anomalies {
			if a.Offset > int64(len(data)) {
				t.Fatalf("iter %d: offset %d beyond %d", iter, a.Offset, len(data))
			}
			if a.Interval.End < a.Interval.Start {
				t.Fatalf("iter %d: inverted interval %v", iter, a.Interval)
			}
		}
		for _, b := range res.Blocks {
			if b.Offset < 0 || b.Offset > int64(len(data)) {
				t.Fatalf("iter %d: block offset %d beyond %d", iter, b.Offset, len(data))
			}
			if b.Frame != nil && b.Offset+int64(b.Size) > int64(len(data)) {
				t.Fatalf("iter %d: block %d+%d beyond %d", iter, b.Offset, b.Size, len(data))
			}
		}
	}
}

// TestRTPParserNeverReadsOutOfBounds fuzzes RTP record lengths.
func TestRTPParserNeverReadsOutOfBounds(t *testing.T) {
	base := BuildRTP(7, 32, true).Data
	rng := rand.New(rand.NewSource(2))
	for iter := 0; iter < 200; iter++ {
		data := append([]byte(nil), base...)
		if iter%2 == 0 {
			data = data[:rng.Intn(len(data))+1]
		} else {
			for i := 0; i < 1+rng.Intn(4); i++ {
				data[rng.Intn(len(data))] ^= byte(1 + rng.Intn(255))
			}
		}
		r := ParseRTPFile(data, "rtp", 90000)
		if len(r.Ordered) > 0 {
			_, _, stats := ReorderStream(r.Ordered, ReorderOptions{WaitWindow: 8})
			if stats.Ordered < 0 || stats.Missing < 0 {
				t.Fatalf("iter %d: negative stats %+v", iter, stats)
			}
		}
		for _, a := range r.Anomalies {
			if a.Offset > int64(len(data)) {
				t.Fatalf("iter %d: offset %d beyond %d", iter, a.Offset, len(data))
			}
		}
	}
}
