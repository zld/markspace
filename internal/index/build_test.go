package index

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"mediavault/internal/clock"
	"mediavault/internal/wav"
)

func wantClockCode(t *testing.T, err error, code string) {
	t.Helper()
	ce, ok := err.(*clock.Error)
	if !ok || ce.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

// writeStereo16 writes a WAV with `frames` frames (4 bytes each); the
// payload bytes are a deterministic counter so exact slicing can be
// verified.
func writeStereo16(t *testing.T, frames int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "src.wav")
	dataLen := frames * 4
	var b []byte
	put32 := func(v uint32) {
		buf := make([]byte, 4)
		binary.LittleEndian.PutUint32(buf, v)
		b = append(b, buf...)
	}
	put16 := func(v uint16) {
		buf := make([]byte, 2)
		binary.LittleEndian.PutUint16(buf, v)
		b = append(b, buf...)
	}
	b = append(b, "RIFF"...)
	put32(uint32(36 + dataLen))
	b = append(b, "WAVE"...)
	b = append(b, "fmt "...)
	put32(16)
	put16(1)
	put16(2)
	put32(48000)
	put32(48000 * 2 * 2)
	put16(4)
	put16(16)
	b = append(b, "data"...)
	put32(uint32(dataLen))
	for i := 0; i < dataLen; i++ {
		b = append(b, byte(i*7+1))
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBuildBlockLayout(t *testing.T) {
	p := writeStereo16(t, 10)
	fr, err := wav.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer fr.Close()
	ix, err := Build(fr, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(ix.Blocks) != 4 {
		t.Fatalf("want 4 blocks, got %d", len(ix.Blocks))
	}
	want := []struct{ s, e, n int64 }{
		{0, 3, 3}, {3, 6, 3}, {6, 9, 3}, {9, 10, 1},
	}
	for i, blk := range ix.Blocks {
		if blk.StartSample != want[i].s || blk.EndSample != want[i].e || blk.Frames != want[i].n {
			t.Fatalf("block %d span wrong: %+v", i, blk)
		}
		if blk.Length != want[i].n*4 {
			t.Fatalf("block %d byte length wrong", i)
		}
		// Offset must point exactly at the first frame of the block.
		if blk.ByteOffset != fr.Format.DataOffset+want[i].s*4 {
			t.Fatalf("block %d byte offset wrong", i)
		}
	}
	if _, err := Build(fr, 0); err != nil {
		wantClockCode(t, err, ErrBadBlockSize)
	} else {
		t.Fatalf("want %s, got nil", ErrBadBlockSize)
	}
}

func TestReadRangeZeroDeviation(t *testing.T) {
	p := writeStereo16(t, 10)
	fr, _ := wav.Open(p)
	defer fr.Close()
	ix, _ := Build(fr, 3)

	// A window spanning three blocks must equal the exact contiguous
	// payload slice, proving head and tail sample deviation are zero.
	got, err := ix.ReadRange(fr, 2, 9)
	if err != nil {
		t.Fatal(err)
	}
	want, err := fr.ReadFrames(2, 9)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("length %d != %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("byte %d differs: %d != %d", i, got[i], want[i])
		}
	}

	spans, err := ix.Lookup(2, 9)
	if err != nil || len(spans) != 3 {
		t.Fatalf("want 3 covering spans, got %d (err=%v)", len(spans), err)
	}
	if spans[0].ReadStart != 2 || spans[2].ReadEnd != 9 {
		t.Fatalf("trimmed window boundaries wrong: %+v", spans)
	}

	if _, err := ix.ReadRange(fr, 0, 11); err != nil {
		wantClockCode(t, err, ErrRangeInvalid)
	} else {
		t.Fatalf("out-of-bounds range must fail, got nil")
	}
}

func TestEventWindowUsesSharedMapper(t *testing.T) {
	p := writeStereo16(t, 48000)
	fr, _ := wav.Open(p)
	defer fr.Close()
	ix, _ := Build(fr, 1024)
	m := &clock.Mapper{SampleRate: 48000, TotalFrames: ix.TotalFrames}

	// Exactly aligned events: zero time error expected.
	s, e, err := ix.EventWindow(m, clock.Rational{Num: 1, Den: 4}, clock.Rational{Num: 1, Den: 2})
	if err != nil {
		t.Fatal(err)
	}
	if s != 12000 || e != 24000 {
		t.Fatalf("window [%d,%d), want [12000,24000)", s, e)
	}
	// Out-of-range end event must surface the clock error.
	if _, _, err := ix.EventWindow(m, clock.Rational{Num: 0, Den: 1}, clock.Rational{Num: 2, Den: 1}); err == nil {
		t.Fatal("window past material end must fail")
	}
}
