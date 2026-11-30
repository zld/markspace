package audio

import (
	"testing"

	"avcheck/internal/clock"
	"avcheck/internal/fault"
)

func TestLayoutLookup(t *testing.T) {
	for _, name := range []string{"mono", "stereo", "5.1", "7.1", "5.1.2"} {
		l, err := Lookup(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if l.Name != name || l.Count() == 0 {
			t.Fatalf("lookup %s = %+v", name, l)
		}
	}
	if _, err := Lookup("quad"); err == nil {
		t.Fatal("unsupported layout accepted")
	} else if r, _ := fault.ReasonOf(err); r != fault.ReasonUnsupportedAudio {
		t.Fatalf("reason = %q", r)
	}
}

func TestFromChannelCountRejectsAmbiguous(t *testing.T) {
	if l, err := FromChannelCount(6, 0); err != nil || l.Name != "5.1" {
		t.Fatalf("6ch = %+v, %v", l, err)
	}
	if _, err := FromChannelCount(8, 12); err == nil {
		t.Fatal("ambiguous 8ch accepted")
	}
	if _, err := FromChannelCount(0, 12); err == nil {
		t.Fatal("zero channels accepted")
	}
}

func TestParseChnlDefinedLayout(t *testing.T) {
	payload := []byte{0, 0, 0, 0, 1, 3}
	c, err := ParseChnl(payload, 40)
	if err != nil {
		t.Fatal(err)
	}
	l, err := LayoutFromChnl(c, 40)
	if err != nil || l.Name != "5.1" {
		t.Fatalf("layout = %+v, %v", l, err)
	}
	if _, err := LayoutFromChnl(Chnl{DefinedLayout: 99}, 40); err == nil {
		t.Fatal("unknown defined layout accepted")
	}
}

func TestParseChnlCustomOrder(t *testing.T) {
	// Full box header, structure=1, layout=0, map=0, count=2, order L,R.
	payload := []byte{0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2, 1, 2}
	c, err := ParseChnl(payload, 0)
	if err != nil {
		t.Fatal(err)
	}
	l, err := LayoutFromChnl(c, 0)
	if err != nil || l.Name != "stereo" {
		t.Fatalf("layout = %+v, %v", l, err)
	}
	if _, err := ParseChnl([]byte{0, 0, 0, 0, 1, 0}, 0); err == nil {
		t.Fatal("short custom chnl accepted")
	}
}

func TestNormalizeConflictAndSampleRate(t *testing.T) {
	norm, err := Normalize(Track{
		ChannelCount: 6,
		Rates:        []SampleRate{{Hz: 48000, Offset: 10}, {Hz: 44100, Offset: 99}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if norm.SourceLayout.Name != "5.1" || norm.TargetLayout.Name != "5.1" {
		t.Fatalf("layouts %+v -> %+v", norm.SourceLayout, norm.TargetLayout)
	}
	if norm.TargetRate != 48000 || norm.SourceRate != 48000 {
		t.Fatalf("rates %d/%d", norm.SourceRate, norm.TargetRate)
	}
	if len(norm.Rates) != 1 || norm.Rates[0].Ratio != (clock.Ratio{Num: 160, Den: 147}) {
		t.Fatalf("rate mapping %+v", norm.Rates)
	}
	if len(norm.Channels) != 6 || norm.Channels[0].Speaker != "L" {
		t.Fatalf("channels %+v", norm.Channels)
	}
}

func TestNormalizeChannelConflict(t *testing.T) {
	bad := Layout5_1
	_, err := Normalize(Track{ChannelCount: 6, Layout: &bad, Rates: []SampleRate{{Hz: 48000}}})
	if err != nil {
		t.Fatalf("matching count should pass: %v", err)
	}
	mono := Mono
	_, err = Normalize(Track{ChannelCount: 6, Layout: &mono, Rates: []SampleRate{{Hz: 48000}}})
	if err == nil {
		t.Fatal("channels/layout conflict accepted")
	} else if r, _ := fault.ReasonOf(err); r != fault.ReasonAudioConflict {
		t.Fatalf("reason = %q", r)
	}
}

func TestNormalizeMissingRate(t *testing.T) {
	_, err := Normalize(Track{ChannelCount: 2})
	if err == nil {
		t.Fatal("missing rate accepted")
	} else if r, _ := fault.ReasonOf(err); r != fault.ReasonSampleRate {
		t.Fatalf("reason = %q", r)
	}
}
