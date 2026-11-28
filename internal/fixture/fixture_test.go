package fixture

import (
	"bytes"
	"testing"
)

func TestFixturesAreDeterministic(t *testing.T) {
	if !bytes.Equal(MP4Normal(), MP4Normal()) {
		t.Fatal("MP4Normal is not deterministic")
	}
	if !bytes.Equal(TSNormal(), TSNormal()) {
		t.Fatal("TSNormal is not deterministic")
	}
	if !bytes.Equal(RTPWrapped(), RTPWrapped()) {
		t.Fatal("RTPWrapped is not deterministic")
	}
}

func TestMP4NormalShape(t *testing.T) {
	b := MP4Normal()
	if len(b) < 8 || string(b[4:8]) != "ftyp" {
		t.Fatalf("fixture must begin with ftyp")
	}
	// Twelve samples across three tracks, each prefixed with the magic.
	count := 0
	for i := 0; i+4 <= len(b); {
		size := int(uint32(b[i])<<24 | uint32(b[i+1])<<16 | uint32(b[i+2])<<8 | uint32(b[i+3]))
		if i+8 > len(b) || size < 8 || i+size > len(b) {
			break
		}
		if string(b[i+4:i+8]) == "mdat" {
			body := b[i+8 : i+size]
			for j := 0; j < len(body); j++ {
				if body[j] == SampleMagic {
					count++
				}
			}
		}
		i += size
	}
	if count < NormalSampleCount {
		t.Fatalf("mdat carries %d magic markers, want at least %d", count, NormalSampleCount)
	}
}

func TestMP4ChunkPastEOFChangesOnlyAnOffset(t *testing.T) {
	base := MP4Normal()
	bad := MP4ChunkPastEOF(0, 2)
	if len(base) != len(bad) {
		t.Fatalf("mutation changed the file length")
	}
	diff := 0
	for i := range base {
		if base[i] != bad[i] {
			diff++
		}
	}
	if diff == 0 || diff > 4 {
		t.Fatalf("expected a 1-4 byte change, saw %d", diff)
	}
	if bytes.Equal(base, bad) {
		t.Fatal("fixture was not mutated")
	}
}

func TestTSFixturePackets(t *testing.T) {
	b := TSNormal()
	if len(b)%TSPacketSize != 0 {
		t.Fatalf("TS length %d is not a multiple of %d", len(b), TSPacketSize)
	}
	for i := 0; i < len(b); i += TSPacketSize {
		if b[i] != 0x47 {
			t.Fatalf("packet %d lacks sync byte", i/TSPacketSize)
		}
	}
	corrupt := TSCorrupt()
	if corrupt[3*TSPacketSize] == 0x47 {
		t.Fatal("TSCorrupt did not clobber the sync byte")
	}
}

func TestRTPFixtureRecords(t *testing.T) {
	b := RTPWrapped()
	records := 0
	for i := 0; i+4 <= len(b); {
		n := int(uint32(b[i])<<24 | uint32(b[i+1])<<16 | uint32(b[i+2])<<8 | uint32(b[i+3]))
		if n <= 0 || i+4+n > len(b) {
			t.Fatalf("bad record length %d at %d", n, i)
		}
		records++
		i += 4 + n
	}
	if records != RTPSampleCount {
		t.Fatalf("records = %d, want %d", records, RTPSampleCount)
	}
}

func TestTruncate(t *testing.T) {
	b := MP4Normal()
	if got := len(Truncate(b, 10)); got != len(b)-10 {
		t.Fatalf("truncated length = %d", got)
	}
	if Truncate(b, len(b)) != nil {
		t.Fatal("full truncation must yield nil")
	}
}
