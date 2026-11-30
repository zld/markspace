package mp4

import (
	"bytes"
	"encoding/binary"
	"testing"

	"mediasync/internal/clock"
	"mediasync/internal/fixture"
	"mediasync/internal/mserr"
)

func videoSpec(frames int) fixture.TrackSpec {
	return fixture.TrackSpec{
		ID: 1, Kind: "video", Timescale: 90000, FrameDur: 3000,
		Frames: frames, KeyEvery: 30, SampleSize: 200, Width: 320, Height: 180,
	}
}

func scanBytes(t *testing.T, data []byte) (*Timeline, error) {
	t.Helper()
	return Scan(bytes.NewReader(data), clock.Canonical, DefaultLimits())
}

func TestScanProgressive(t *testing.T) {
	data, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks:        []fixture.TrackSpec{videoSpec(60)},
		Seed:          1,
		StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tl, err := scanBytes(t, data)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(tl.Tracks) != 1 {
		t.Fatalf("tracks=%d", len(tl.Tracks))
	}
	tr := tl.Tracks[0]
	if tr.Kind != KindVideo || tr.ID != 1 || tr.Timescale != 90000 {
		t.Fatalf("track=%+v", tr)
	}
	if len(tr.Samples) != 60 {
		t.Fatalf("samples=%d", len(tr.Samples))
	}
	// 30 fps CFR: frame 0 at 0, frame 1 at 3000 ticks.
	if tr.Samples[0].Decode != 0 || tr.Samples[1].Decode != 3000 {
		t.Fatalf("sample times %d %d", tr.Samples[0].Decode, tr.Samples[1].Decode)
	}
	// Keyframes at samples 0, 30.
	kf := tr.Keyframes()
	if len(kf) != 2 || kf[0] != 0 || kf[1] != 90000 {
		t.Fatalf("keyframes=%v", kf)
	}
	if !tl.FastStart {
		t.Fatalf("expected fast start")
	}
	// Sample offsets should point inside mdat and increase.
	if tr.Samples[0].Offset <= 0 {
		t.Fatalf("offset not resolved: %d", tr.Samples[0].Offset)
	}
}

func TestScanVFRUsesRealDurations(t *testing.T) {
	data, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks:        []fixture.TrackSpec{videoSpec(30)},
		Seed:          2,
		VFR:           true,
		StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tl, err := scanBytes(t, data)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	samples := tl.Tracks[0].Samples
	// Cadence: each third frame is 1.5 periods (4500 ticks instead of 3000).
	// Frame 2 starts after 3000+3000, frame 3 after +4500.
	if samples[2].Decode != 6000 {
		t.Fatalf("frame2 decode=%d", samples[2].Decode)
	}
	if samples[3].Decode != 10500 {
		t.Fatalf("frame3 decode=%d want 10500", samples[3].Decode)
	}
}

func TestScanFragmented(t *testing.T) {
	data, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks:         []fixture.TrackSpec{videoSpec(25)},
		Seed:           3,
		Fragmented:     true,
		FragmentFrames: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	tl, err := scanBytes(t, data)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if !tl.Fragmented {
		t.Fatalf("expected fragmented")
	}
	tr := tl.Tracks[0]
	if len(tr.Samples) != 25 {
		t.Fatalf("samples=%d", len(tr.Samples))
	}
	// First sample decode 0; samples 0,30.. none here; key every 30 so only
	// sample 0 is a keyframe.
	if tr.Samples[0].Composition != 0 {
		t.Fatalf("first comp=%d", tr.Samples[0].Composition)
	}
	if !tr.Samples[0].Keyframe {
		t.Fatalf("first sample should be keyframe")
	}
	if tr.Samples[1].Keyframe {
		t.Fatalf("sample 1 should not be keyframe")
	}
}

func TestScanTruncated(t *testing.T) {
	full, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks:        []fixture.TrackSpec{videoSpec(60)},
		Seed:          4,
		StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cut := full[:len(full)-40]
	tl, err := scanBytes(t, cut)
	if err == nil {
		t.Fatalf("expected truncation error, timeline=%+v", tl)
	}
	if !mserr.HasCode(err, mserr.TruncatedInput) {
		t.Fatalf("expected TruncatedInput, got %v", err)
	}
	e, _ := mserr.From(err)
	if !e.HasByte {
		t.Fatalf("truncation should carry a byte offset: %v", e)
	}
	if tl != nil {
		t.Fatalf("truncated input must not produce a timeline")
	}
}

func TestScanRejectsGarbage(t *testing.T) {
	data := bytes.Repeat([]byte{0xff}, 100)
	if _, err := scanBytes(t, data); err == nil {
		t.Fatalf("expected error for garbage")
	}
}

func TestScanAudioAndVideoTwoTracks(t *testing.T) {
	data, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{
			videoSpec(20),
			{ID: 2, Kind: "audio", Timescale: 48000, FrameDur: 1024, Frames: 40, SampleSize: 120},
		},
		Seed:          5,
		StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tl, err := scanBytes(t, data)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(tl.Tracks) != 2 {
		t.Fatalf("tracks=%d", len(tl.Tracks))
	}
	if tl.Tracks[0].Kind != KindVideo || tl.Tracks[1].Kind != KindAudio {
		t.Fatalf("kinds %v %v", tl.Tracks[0].Kind, tl.Tracks[1].Kind)
	}
	if tl.Tracks[1].Name != "audio:2" {
		t.Fatalf("name=%s", tl.Tracks[1].Name)
	}
}

func TestScanNonFastStart(t *testing.T) {
	// mdat before moov: the scanner must still resolve frames and report
	// FastStart=false.
	data, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{videoSpec(10)},
		Seed:   1,
	})
	if err != nil {
		t.Fatal(err)
	}
	tl, err := scanBytes(t, data)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if tl.FastStart {
		t.Fatalf("expected non-fast-start layout")
	}
	if len(tl.Tracks[0].Samples) != 10 {
		t.Fatalf("samples=%d", len(tl.Tracks[0].Samples))
	}
}

func TestScanNeverPanicsOnTruncation(t *testing.T) {
	// Every truncation prefix must fail cleanly without panicking or
	// fabricating a timeline.
	base, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{videoSpec(20)}, Seed: 1, StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for cut := 1; cut <= len(base); cut += 7 {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic at cut=%d: %v", cut, r)
				}
			}()
			tl, err := Scan(bytes.NewReader(base[:cut]), clock.Canonical, DefaultLimits())
			if cut < len(base) && err == nil && tl != nil {
				// A prefix that omits trailing bytes of any box must be
				// reported, never accepted as complete.
				t.Fatalf("cut=%d accepted as complete", cut)
			}
		}()
	}
}

func TestScanCTTSComposition(t *testing.T) {
	// A ctts that delays every sample by 1500 media units must appear only
	// in Composition, not Decode.
	spec := videoSpec(10)
	spec.CompositionDelay = 1500
	data, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{spec}, Seed: 1, StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tl, err := scanBytes(t, data)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	for i, s := range tl.Tracks[0].Samples {
		if s.Decode != int64(i)*3000 {
			t.Fatalf("sample %d decode=%d want %d", i, s.Decode, i*3000)
		}
		if s.Composition != int64(i)*3000+1500 {
			t.Fatalf("sample %d composition=%d want %d", i, s.Composition, i*3000+1500)
		}
	}
}

// mkrawBox builds a box with a 32-bit size prefix.
func mkrawBox(typ string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b, uint32(8+len(payload)))
	copy(b[4:8], typ)
	copy(b[8:], payload)
	return b
}

func TestScanDeeplyNestedNoPanic(t *testing.T) {
	// Deeply nested container boxes must fail cleanly, never overflow.
	inner := mkrawBox("free", nil)
	for i := 0; i < 200; i++ {
		inner = mkrawBox("trak", inner)
	}
	file := mkrawBox("moov", inner)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic: %v", r)
		}
	}()
	Scan(bytes.NewReader(file), clock.Canonical, DefaultLimits())
}

func TestScanEmptyMoovToEOF(t *testing.T) {
	// A moov with size 0 (extends to EOF) and no children must be rejected.
	b := make([]byte, 8)
	copy(b[4:8], "moov") // size stays 0
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic: %v", r)
		}
	}()
	if _, err := Scan(bytes.NewReader(b), clock.Canonical, DefaultLimits()); err == nil {
		t.Fatal("expected error for empty moov")
	}
}

func TestScanConstantSampleSize(t *testing.T) {
	// stsz with a non-zero constant sample_size carries no per-sample
	// entries. The scanner must apply the constant to every sample rather
	// than indexing an empty EntrySize slice.
	data, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{videoSpec(5)}, Seed: 1, StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	idx := bytes.Index(data, []byte("stsz"))
	if idx < 0 {
		t.Fatal("fixture has no stsz box")
	}
	// stsz payload: version/flags(4), sample_size(4), sample_count(4).
	data[idx+4+7] = 32 // set sample_size = 32
	tl, err := scanBytes(t, data)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	for _, s := range tl.Tracks[0].Samples {
		if s.Size != 32 {
			t.Fatalf("size=%d want 32", s.Size)
		}
	}
}

func TestScanEnforcesSampleLimit(t *testing.T) {
	// A track declaring more samples than the scan limit must be rejected
	// before any large allocation.
	data, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{videoSpec(50)}, Seed: 1, StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	lim := DefaultLimits()
	lim.MaxSamples = 10
	if _, err := Scan(bytes.NewReader(data), clock.Canonical, lim); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected OutOfBounds, got %v", err)
	}
}

func TestScanRejectsSampleOutsideMdat(t *testing.T) {
	// A chunk offset pointing outside every mdat describes non-media bytes;
	// the scanner must reject it rather than fabricating a frame.
	data, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{videoSpec(5)}, Seed: 1, StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	idx := bytes.Index(data, []byte("stco"))
	if idx < 0 {
		t.Fatal("fixture has no stco box")
	}
	// stco payload: version/flags(4), entry_count(4), first chunk offset(4).
	p := idx + 4 + 8
	binary.BigEndian.PutUint32(data[p:], 10)
	if _, err := scanBytes(t, data); !mserr.HasCode(err, mserr.InvalidSample) {
		t.Fatalf("expected InvalidSample, got %v", err)
	}
}
