package audio

import (
	"encoding/binary"
	"math"
	"testing"

	"mediasync/internal/fault"
	"mediasync/internal/timeline"
)

// tone writes n interleaved 16-bit frames of a point on a sine wave.
func tone(nFrames, channels int, amplitude float64, freq float64, rate int) []byte {
	buf := make([]byte, nFrames*channels*2)
	for i := 0; i < nFrames; i++ {
		v := int16(amplitude * math.Sin(2*math.Pi*freq*float64(i)/float64(rate)))
		for c := 0; c < channels; c++ {
			binary.LittleEndian.PutUint16(buf[(i*channels+c)*2:], uint16(v))
		}
	}
	return buf
}

func TestAnalyzeTone(t *testing.T) {
	f := Format{SampleRate: 48000, Channels: 1, BitsPerSample: 16}
	// 440 Hz at 48 kHz puts a sample on each sine peak: 0.5 full scale.
	st, rep := Analyze(tone(4800, 1, 0.5*32767, 440, 48000), f)
	if rep.HasErrors() {
		t.Fatalf("unexpected faults: %+v", rep.Faults)
	}
	if st.Frames != 4800 {
		t.Fatalf("frames = %d", st.Frames)
	}
	if st.Peak < 16300 || st.Peak > 16400 {
		t.Fatalf("peak = %d, want near 16383", st.Peak)
	}
	if math.IsInf(st.PeakDBFS, 0) || math.IsNaN(st.PeakDBFS) || st.PeakDBFS > -5.9 || st.PeakDBFS < -6.1 {
		t.Fatalf("peak dBFS = %v", st.PeakDBFS)
	}
	wantRMS := 20 * math.Log10(16383/math.Sqrt2/32767)
	if math.Abs(st.RMSDBFS-wantRMS) > 0.5 {
		t.Fatalf("rms dBFS = %v, want %v", st.RMSDBFS, wantRMS)
	}
	if st.Clipped != 0 {
		t.Fatalf("clipped = %d", st.Clipped)
	}
}

func TestAnalyzeSilenceIsFinite(t *testing.T) {
	f := Format{SampleRate: 8000, Channels: 2, BitsPerSample: 16}
	st, _ := Analyze(make([]byte, 320), f)
	if st.PeakDBFS != SilenceFloorDBFS || st.RMSDBFS != SilenceFloorDBFS {
		t.Fatalf("silence dBFS = %v/%v", st.PeakDBFS, st.RMSDBFS)
	}
	if math.IsInf(st.PeakDBFS, 0) || math.IsNaN(st.RMSDBFS) {
		t.Fatal("silence statistics must be finite")
	}
	if st.Frames != 80 {
		t.Fatalf("frames = %d", st.Frames)
	}
}

func TestAnalyzeClippingAndFormats(t *testing.T) {
	f16 := Format{SampleRate: 8000, Channels: 1, BitsPerSample: 16}
	// Two full-scale frames: 0x8000 (-32768) ahead of 0x7fff (32767).
	full := []byte{0x00, 0x80, 0xff, 0x7f, 0x00, 0x80, 0xff, 0x7f}
	st, _ := Analyze(full, f16)
	if st.Peak != 32768 {
		t.Fatalf("peak = %d", st.Peak)
	}
	if st.Clipped != 4 {
		t.Fatalf("clipped frames = %d, want 4", st.Clipped)
	}
	if st.PeakDBFS > 0.001 {
		t.Fatalf("full-scale peak dBFS = %v, must not exceed 0 dBFS", st.PeakDBFS)
	}

	f8 := Format{SampleRate: 8000, Channels: 1, BitsPerSample: 8}
	st, _ = Analyze([]byte{0, 128, 255}, f8)
	if st.Peak != 128 {
		t.Fatalf("8-bit peak = %d", st.Peak)
	}
	if st.DC != int64((0-128)+(128-128)+(255-128))/3 {
		t.Fatalf("8-bit DC = %d", st.DC)
	}

	f24 := Format{SampleRate: 8000, Channels: 1, BitsPerSample: 24}
	st, _ = Analyze([]byte{0xff, 0xff, 0x7f, 0x00, 0x00, 0x80}, f24)
	if st.Peak != 8388608 {
		t.Fatalf("24-bit peak = %d", st.Peak)
	}
}

func TestAnalyzePartialFrame(t *testing.T) {
	f := Format{SampleRate: 8000, Channels: 2, BitsPerSample: 16}
	data := make([]byte, f.FrameSize()*3+2)
	st, rep := Analyze(data, f)
	if st.Frames != 3 {
		t.Fatalf("frames = %d", st.Frames)
	}
	if kinds := rep.Faults; len(kinds) != 1 || kinds[0].Kind != fault.KindTruncatedSegment {
		t.Fatalf("partial frame not reported: %+v", rep.Faults)
	} else if kinds[0].Bytes == nil || kinds[0].Bytes.Start != 12 || kinds[0].Bytes.End != 14 {
		t.Fatalf("partial frame range = %+v", kinds[0].Bytes)
	}
}

func TestAnalyzeRejectsBadFormat(t *testing.T) {
	for _, f := range []Format{
		{SampleRate: 0, Channels: 1, BitsPerSample: 16},
		{SampleRate: 8000, Channels: 0, BitsPerSample: 16},
		{SampleRate: 8000, Channels: 1, BitsPerSample: 12},
	} {
		if _, rep := Analyze(nil, f); !rep.HasErrors() {
			t.Fatalf("format %+v not rejected", f)
		}
	}
}

func TestAlign(t *testing.T) {
	f := Format{SampleRate: 48000, Channels: 2, BitsPerSample: 16}
	ts := timeline.MustRational(48000, 1)
	// 48000 frames spanning 48000 ticks on a 48000/1 track.
	d, rep := Align(48000, f, ts, 0, 48000, 1)
	if d != 0 || rep.HasErrors() {
		t.Fatalf("exact align delta=%d faults=%+v", d, rep.Faults)
	}
	d, rep = Align(47999, f, ts, 0, 48000, 1)
	if d != 1 || rep.HasErrors() {
		t.Fatalf("one-tick align should pass: delta=%d %+v", d, rep.Faults)
	}
	d, rep = Align(47000, f, ts, 0, 48000, 1)
	if d != 1000 || !rep.HasErrors() {
		t.Fatalf("misaligned buffer not reported: delta=%d %+v", d, rep.Faults)
	}
	if rep.Faults[0].Ticks == nil || rep.Faults[0].Ticks.End != 48000 {
		t.Fatalf("alignment fault not located: %+v", rep.Faults[0])
	}
}
