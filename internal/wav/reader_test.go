package wav

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// buildWAV assembles a minimal PCM WAV. extra is appended after the
// data chunk so partial-frame and truncation cases can be constructed.
func buildWAV(t *testing.T, path string, rate uint32, ch, bits uint16, frames int, extra []byte, fixSizes bool) {
	t.Helper()
	frameSize := int(ch) * int(bits) / 8
	dataLen := frames*frameSize + len(extra)
	var b []byte
	put := func(p []byte, v uint32) { binary.LittleEndian.PutUint32(p, v) }
	put16 := func(p []byte, v uint16) { binary.LittleEndian.PutUint16(p, v) }

	hdr := make([]byte, 12)
	copy(hdr[0:4], "RIFF")
	copy(hdr[8:12], "WAVE")
	fmtc := make([]byte, 24)
	copy(fmtc[0:4], "fmt ")
	put(fmtc[4:8], 16)
	put16(fmtc[8:10], 1) // PCM
	put16(fmtc[10:12], ch)
	put(fmtc[12:16], rate)
	put(fmtc[16:20], rate*uint32(ch)*uint32(bits)/8)
	put16(fmtc[20:22], uint16(frameSize))
	put16(fmtc[22:24], bits)
	dh := make([]byte, 8)
	copy(dh[0:4], "data")
	put(dh[4:8], uint32(dataLen))
	payload := make([]byte, frames*frameSize)
	for i := range payload {
		payload[i] = byte(i + 1)
	}
	b = append(b, hdr...)
	b = append(b, fmtc...)
	b = append(b, dh...)
	b = append(b, payload...)
	b = append(b, extra...)
	if fixSizes {
		put(b[4:8], uint32(len(b)-8))
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
}

func openIn(t *testing.T, name string, mutate func([]byte)) (*Reader, string, error) {
	dir := t.TempDir()
	p := filepath.Join(dir, name)
	buildWAV(t, p, 48000, 2, 16, 8, nil, true)
	if mutate != nil {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		mutate(raw)
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Open(p)
	return r, p, err
}

func TestOpenValid(t *testing.T) {
	r, _, err := openIn(t, "ok.wav", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer r.Close()
	if r.Format.SampleRate != 48000 || r.Format.Channels != 2 || r.Format.BitsPerSample != 16 {
		t.Fatalf("unexpected format: %+v", r.Format)
	}
	if r.Format.FrameSize != 4 || r.Format.Frames != 8 {
		t.Fatalf("bad layout: %+v", r.Format)
	}
	b, err := r.ReadFrames(2, 4)
	if err != nil || len(b) != 8 {
		t.Fatalf("range read: %v len=%d", err, len(b))
	}
	// First byte of frame 2 is payload offset 2*4=0 -> value 9.
	if b[0] != 9 {
		t.Fatalf("range read offset mismatch, got byte %d", b[0])
	}
}

func TestTruncatedHeader(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "trunc.wav")
	buildWAV(t, p, 48000, 1, 16, 4, nil, true)
	raw, _ := os.ReadFile(p)
	if err := os.WriteFile(p, raw[:14], 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Open(p)
	if r != nil {
		t.Fatal("reader must be nil on structural failure")
	}
	we, ok := err.(*Error)
	if !ok || we.Code != ErrTruncatedHeader {
		t.Fatalf("want %s, got %v", ErrTruncatedHeader, err)
	}
}

func TestBadRIFFAndWAVE(t *testing.T) {
	cases := map[string]func([]byte){
		"riff": func(b []byte) { copy(b[0:4], "RIFX") },
		"wave": func(b []byte) { copy(b[8:12], "AVI ") },
	}
	want := map[string]string{"riff": ErrNotRIFF, "wave": ErrNotWAVE}
	for name, mut := range cases {
		r, _, err := openIn(t, name+".wav", mut)
		if r != nil {
			t.Fatalf("%s: reader must be nil", name)
		}
		we := err.(*Error)
		if we.Code != want[name] || we.Offset < 0 || we.Path == "" {
			t.Fatalf("%s: %+v", name, we)
		}
	}
}

func TestBadChunkLengthAndLayout(t *testing.T) {
	// data chunk claims more than the RIFF container holds. Its size
	// field lives directly after the "data" identifier.
	r, _, err := openIn(t, "len.wav", func(b []byte) {
		dataSizeOff := 12 + 24 + 4
		binary.LittleEndian.PutUint32(b[dataSizeOff:], uint32(len(b)*2))
	})
	if r != nil || err.(*Error).Code != ErrBadChunkLength {
		t.Fatalf("want bad chunk length, got %v", err)
	}
	// block alignment disagrees with channels*bits/8 (fmt payload+12).
	r, _, err = openIn(t, "align.wav", func(b []byte) {
		binary.LittleEndian.PutUint16(b[20+12:], 3)
	})
	if r != nil || err.(*Error).Code != ErrBadLayout {
		t.Fatalf("want bad layout, got %v", err)
	}
	// non-PCM format tag (fmt payload+0).
	r, _, err = openIn(t, "codec.wav", func(b []byte) {
		binary.LittleEndian.PutUint16(b[20:], 3)
	})
	if r != nil || err.(*Error).Code != ErrUnsupportedCodec {
		t.Fatalf("want unsupported codec, got %v", err)
	}
}

func TestPartialFrameKeepsCompleteFrames(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "partial.wav")
	// 8 complete stereo/16-bit frames plus 3 stray bytes.
	buildWAV(t, p, 48000, 2, 16, 8, []byte{0xAA, 0xBB, 0xCC}, true)
	r, err := Open(p)
	if r == nil {
		t.Fatal("reader should remain usable")
	}
	defer r.Close()
	we, ok := err.(*Error)
	if !ok || we.Code != ErrPartialFrame {
		t.Fatalf("want partial frame, got %v", err)
	}
	if r.Format.Frames != 8 {
		t.Fatalf("want 8 salvageable frames, got %d", r.Format.Frames)
	}
	if we.Offset != r.Format.DataOffset+8*int64(r.Format.FrameSize) {
		t.Fatalf("bad partial offset: %d", we.Offset)
	}
	if _, err := r.ReadFrames(0, 8); err != nil {
		t.Fatalf("complete frames must remain readable: %v", err)
	}
	if _, err := r.ReadFrames(0, 9); err.(*Error).Code != ErrRangeOutOfBounds {
		t.Fatalf("want range error, got %v", err)
	}
}
