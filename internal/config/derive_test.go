package cfg

import (
	"testing"

	"regress/internal"
)

func goodVideo() VideoParams {
	return VideoParams{
		Width: 1920, Height: 1080, Color: "nclx",
		Primaries: 1, Transfer: 1, Matrix: 1,
		QualityScore: 85, TargetBPS: 4_000_000,
	}
}

func goodAudio() AudioParams {
	return AudioParams{SampleRate: 48000, Channels: 2, Layout: "stereo"}
}

func TestDeriveKeepWhenWithinBudget(t *testing.T) {
	p, err := Derive(goodVideo(), goodAudio(), DefaultBudget())
	if err != nil {
		t.Fatal(err)
	}
	if p.Resample != nil || p.ChannelMap != nil {
		t.Fatalf("unexpected audio change: %+v %+v", p.Resample, p.ChannelMap)
	}
	if !p.Color.Preserve {
		t.Fatal("color should be preserved")
	}
	if p.EstimatedBPS != 4_000_000 {
		t.Fatalf("bps = %d", p.EstimatedBPS)
	}
	if len(p.Unsatisfied) != 0 {
		t.Fatalf("unexpected unsatisfied: %v", p.Unsatisfied)
	}
	if !hasRule(p, "video.color.preserve") {
		t.Fatalf("rules = %+v", p.Rules)
	}
}

func TestDeriveResampleAndDownmix(t *testing.T) {
	a := AudioParams{SampleRate: 96000, Channels: 6, Layout: "5.1", OutputRate: 48000, OutputLayout: "stereo"}
	p, err := Derive(goodVideo(), a, DefaultBudget())
	if err != nil {
		t.Fatal(err)
	}
	if p.Resample == nil || p.Resample.TargetHz != 48000 || p.Resample.SourceHz != 96000 {
		t.Fatalf("resample = %+v", p.Resample)
	}
	if p.ChannelMap == nil || p.ChannelMap.TargetLayout != "stereo" {
		t.Fatalf("channel map = %+v", p.ChannelMap)
	}
	if len(p.ChannelMap.Matrix) != 2 || len(p.ChannelMap.Matrix[0]) != 6 {
		t.Fatalf("matrix shape = %dx%d", len(p.ChannelMap.Matrix), len(p.ChannelMap.Matrix[0]))
	}
	// Center contributes 0.707 to both L and R.
	if p.ChannelMap.Matrix[0][2] != 0.707 || p.ChannelMap.Matrix[1][2] != 0.707 {
		t.Fatalf("center coeffs = %v %v", p.ChannelMap.Matrix[0][2], p.ChannelMap.Matrix[1][2])
	}
}

func TestDeriveBudgetClamp(t *testing.T) {
	v := goodVideo()
	v.TargetBPS = 20_000_000
	b := DefaultBudget()
	b.MaxBitrateBPS = 8_000_000
	p, err := Derive(v, goodAudio(), b)
	if err != nil {
		t.Fatal(err)
	}
	if p.EstimatedBPS != 8_000_000 {
		t.Fatalf("bps = %d, want clamp to 8e6", p.EstimatedBPS)
	}
	if !hasRule(p, "video.bitrate.clamp") {
		t.Fatalf("rules = %+v", p.Rules)
	}
	if !hasCode(p.Unsatisfied, core.CodeConstraintUnsatisfied) {
		t.Fatalf("expected unsatisfied constraint, got %v", p.Unsatisfied)
	}
}

func TestDeriveResampleCeiling(t *testing.T) {
	a := AudioParams{SampleRate: 44100, Channels: 2, Layout: "stereo", OutputRate: 96000}
	b := DefaultBudget()
	b.MaxResampleHz = 48000
	p, err := Derive(goodVideo(), a, b)
	if err != nil {
		t.Fatal(err)
	}
	if p.Resample == nil || p.Resample.TargetHz != b.MaxResampleHz {
		t.Fatalf("resample = %+v", p.Resample)
	}
	if !hasCode(p.Unsatisfied, core.CodeConstraintUnsatisfied) {
		t.Fatalf("expected unsatisfied, got %v", p.Unsatisfied)
	}
}

func TestDeriveColorConversionIsExplicit(t *testing.T) {
	v := goodVideo()
	v.OutputColor = "p3"
	p, err := Derive(v, goodAudio(), DefaultBudget())
	if err != nil {
		t.Fatal(err)
	}
	if p.Color.Preserve {
		t.Fatal("color should not be preserved when conversion is requested")
	}
	if !hasRule(p, "video.color.convert") {
		t.Fatalf("rules = %+v", p.Rules)
	}
	if !hasCode(p.Unsatisfied, core.CodeConstraintUnsatisfied) {
		t.Fatalf("expected explicit-conversion warning")
	}
}

func TestDeriveQualityBelowFloor(t *testing.T) {
	v := goodVideo()
	v.QualityScore = 40
	p, err := Derive(v, goodAudio(), DefaultBudget())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range p.Unsatisfied {
		if f.Severity == core.SeverityError && f.Code == core.CodeConstraintUnsatisfied {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected error-severity unsatisfied, got %v", p.Unsatisfied)
	}
}

func TestDeriveChannelCeiling(t *testing.T) {
	a := AudioParams{SampleRate: 48000, Channels: 6, Layout: "5.1"}
	b := DefaultBudget()
	b.MaxChannels = 2
	p, err := Derive(goodVideo(), a, b)
	if err != nil {
		t.Fatal(err)
	}
	if p.ChannelMap == nil || p.ChannelMap.TargetLayout != "stereo" {
		t.Fatalf("channel map = %+v", p.ChannelMap)
	}
}

func TestDeriveRejectsBadParams(t *testing.T) {
	cases := []struct {
		name string
		v    VideoParams
		a    AudioParams
		b    Budget
	}{
		{"zero width", VideoParams{QualityScore: 80, TargetBPS: 1000}, goodAudio(), DefaultBudget()},
		{"bad quality", VideoParams{Width: 2, Height: 2, QualityScore: 200, TargetBPS: 1000}, goodAudio(), DefaultBudget()},
		{"zero bps", VideoParams{Width: 2, Height: 2, QualityScore: 80}, goodAudio(), DefaultBudget()},
		{"zero rate", goodVideo(), AudioParams{}, DefaultBudget()},
		{"bad floor", goodVideo(), goodAudio(), Budget{QualityFloor: 200}},
	}
	for _, c := range cases {
		if _, err := Derive(c.v, c.a, c.b); core.CodeOf(err) != core.CodeParamInvalid {
			t.Errorf("%s: code = %q", c.name, core.CodeOf(err))
		}
	}
}

func TestDeriveDeterministic(t *testing.T) {
	v := goodVideo()
	v.TargetBPS = 20_000_000
	a := AudioParams{SampleRate: 96000, Channels: 6, Layout: "5.1", OutputRate: 44100, OutputLayout: "stereo"}
	first, _ := Derive(v, a, DefaultBudget())
	for i := 0; i < 5; i++ {
		got, _ := Derive(v, a, DefaultBudget())
		if got.EstimatedBPS != first.EstimatedBPS || len(got.Rules) != len(first.Rules) {
			t.Fatalf("run %d differs", i)
		}
		for j := range got.Rules {
			if got.Rules[j] != first.Rules[j] {
				t.Fatalf("rule %d differs", j)
			}
		}
	}
}

func hasRule(p Profile, id string) bool {
	for _, r := range p.Rules {
		if r.ID == id {
			return true
		}
	}
	return false
}

func hasCode(fs []core.Finding, code core.Code) bool {
	for _, f := range fs {
		if f.Code == code {
			return true
		}
	}
	return false
}
