package metrics

import (
	"math"
	"testing"
)

func TestComputeBitrate(t *testing.T) {
	b := ComputeBitrate(2_000_000, 2_050_000, 5)
	if !b.Pass {
		t.Fatalf("delta=%f should pass", b.DeltaPct)
	}
	if math.Abs(b.DeltaPct-2.5) > 1e-9 {
		t.Fatalf("delta=%f", b.DeltaPct)
	}
	b = ComputeBitrate(2_000_000, 1_800_000, 5)
	if b.Pass || math.Abs(b.DeltaPct-(-10)) > 1e-9 {
		t.Fatalf("bitrate=%+v", b)
	}
	// Exactly at threshold passes.
	b = ComputeBitrate(100, 105, 5)
	if !b.Pass {
		t.Fatalf("boundary should pass: %+v", b)
	}
}

func TestBitrateFromTrack(t *testing.T) {
	// 1 second, 250000 bytes -> 2 Mbps.
	if got := BitrateFromTrack(250_000, 1_000_000_000); got != 2_000_000 {
		t.Fatalf("got %f", got)
	}
	if got := BitrateFromTrack(1, 0); got != 0 {
		t.Fatalf("zero duration got %f", got)
	}
}

func TestPSNR(t *testing.T) {
	if got := PSNRFromMSE(0); !math.IsInf(got, 1) {
		t.Fatalf("mse 0 -> %f", got)
	}
	p := NewPSNR(40, 35, "x")
	if !p.Pass {
		t.Fatal("40 >= 35 should pass")
	}
	p = NewPSNR(34.9, 35, "x")
	if p.Pass {
		t.Fatal("34.9 < 35 should fail")
	}
}

func TestFramePSNRRange(t *testing.T) {
	ref, dist := FramePair(64, 36, 0, 7)
	db := FramePSNR(ref, dist)
	if db < 35 {
		t.Fatalf("fixture PSNR too low: %f", db)
	}
	if db > 60 {
		t.Fatalf("fixture PSNR implausibly high: %f", db)
	}
	if !math.IsInf(FramePSNR(ref, ref), 1) {
		t.Fatal("identical frames must be +Inf")
	}
}

func TestAlignment(t *testing.T) {
	pairs := []AlignmentPair{
		{Label: "a", CueNs: 0, ManifestNs: 5_000_000},
		{Label: "b", CueNs: 2_000_000_000, ManifestNs: 2_010_000_000},
	}
	a := NewAlignment(pairs, 20)
	if !a.Pass {
		t.Fatalf("alignment should pass: %+v", a)
	}
	if math.Abs(a.MaxErrorMs-10) > 1e-9 {
		t.Fatalf("max=%f", a.MaxErrorMs)
	}
	if math.Abs(a.MeanErrorMs-7.5) > 1e-9 {
		t.Fatalf("mean=%f", a.MeanErrorMs)
	}
	a = NewAlignment([]AlignmentPair{{CueNs: 0, ManifestNs: 25_000_000}}, 20)
	if a.Pass {
		t.Fatal("25ms should fail 20ms threshold")
	}
}

func TestEvaluateOverall(t *testing.T) {
	r := Evaluate(2_000_000, 2_010_000, 40, []AlignmentPair{{CueNs: 0, ManifestNs: 1_000_000}}, DefaultThresholds())
	if !r.Pass() {
		t.Fatalf("expected pass: %+v", r)
	}
	r = Evaluate(2_000_000, 2_500_000, 40, nil, DefaultThresholds())
	if r.Pass() {
		t.Fatal("25% delta should fail")
	}
}

func TestPairCuesByIndexDeterministic(t *testing.T) {
	cues := map[int]int64{2: 200, 1: 100}
	man := map[int]int64{1: 150, 2: 250, 3: 350}
	pairs := PairCuesByIndex(cues, man, "ep")
	if len(pairs) != 2 || pairs[0].Label != "ep#1" || pairs[1].Label != "ep#2" {
		t.Fatalf("pairs=%+v", pairs)
	}
}
