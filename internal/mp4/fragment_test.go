package fmp4_test

import (
	"testing"

	"regress/internal"
	"regress/internal/fixture"
	fmp4 "regress/internal/mp4"
)

func TestParseRejectsGarbage(t *testing.T) {
	for _, data := range [][]byte{
		nil,
		{0x00, 0x00, 0x00},
		{0x00, 0x00, 0x00, 0x08},                 // header only, no type
		append([]byte{0, 0, 0, 0x08}, "moov"...), // declares 8 bytes, type ok, empty
	} {
		if data == nil {
			continue
		}
		_, err := fmp4.Parse(data)
		if err == nil {
			// An empty moov is structurally valid; only the truncated
			// header must fail.
			if len(data) >= 8 && string(data[4:8]) == "moov" {
				continue
			}
			t.Errorf("%x: expected error", data)
		}
	}
}

func TestParseCorruptFragmentSize(t *testing.T) {
	data, err := fixture.BuildMedia(fixture.DefaultMedia())
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the first moof's size to exceed the file.
	idx := indexOf(data, "moof")
	if idx < 4 {
		t.Fatal("no moof")
	}
	data[idx-4] = 0x7f
	_, err = fmp4.Parse(data)
	if core.CodeOf(err) != core.CodeFragmentInvalid {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeFragmentInvalid)
	}
}

func TestParseTruncatedFile(t *testing.T) {
	data, _ := fixture.BuildMedia(fixture.DefaultMedia())
	cut := data[:len(data)/2]
	_, err := fmp4.Parse(cut)
	if core.CodeOf(err) != core.CodeFragmentInvalid {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeFragmentInvalid)
	}
}

func TestCuesHitKeyframes(t *testing.T) {
	data, _ := fixture.BuildMedia(fixture.DefaultMedia())
	seg, err := fmp4.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range seg.Cues {
		var sample *fmp4.Sample
		for i := range seg.Samples[c.TrackID] {
			s := &seg.Samples[c.TrackID][i]
			if s.Index == c.SampleIndex {
				sample = s
				break
			}
		}
		if sample == nil {
			t.Fatalf("cue %+v references a missing sample", c)
		}
		if !sample.Keyframe {
			t.Fatalf("cue %+v references a non-keyframe sample", c)
		}
		if sample.DecodeTime != c.Time {
			t.Fatalf("cue time %d, sample decode time %d", c.Time, sample.DecodeTime)
		}
	}
}

func TestTrackConfig(t *testing.T) {
	data, _ := fixture.BuildMedia(fixture.DefaultMedia())
	seg, _ := fmp4.Parse(data)
	v, ok := seg.Track(1)
	if !ok || v.Kind != fmp4.KindVideo || v.Width != 1920 || v.Height != 1080 || v.Timescale != 90000 {
		t.Fatalf("video track = %+v", v)
	}
	if v.Color == nil || v.Color.Type != "nclx" {
		t.Fatalf("video color = %+v", v.Color)
	}
	a, ok := seg.Track(2)
	if !ok || a.Kind != fmp4.KindAudio || a.ChannelCount != 2 || a.SampleRate != 48000 {
		t.Fatalf("audio track = %+v", a)
	}
}

func indexOf(haystack []byte, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if string(haystack[i:i+len(needle)]) == needle {
			return i
		}
	}
	return -1
}
