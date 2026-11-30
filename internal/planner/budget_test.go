package planner

import (
	"strings"
	"testing"

	"github.com/zld/rtx/internal/clock"
)

func sampleInput() Input {
	// 10 samples over 0.5 s, 400 payload bytes, ~64 kbps.
	return Input{Samples: 10, PayloadBytes: 4000, DurationNS: 500_000_000}
}

func TestEvaluateAcceptsFittingTarget(t *testing.T) {
	in := sampleInput()
	// payload 4000 B over 0.5 s = 64000 bps; plus 160 B overhead = 66560 bps.
	p, err := Evaluate(Request{TargetBPS: 70000, BudgetMS: 1000}, in, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Estimate.Acceptable || len(p.Estimate.Violations) != 0 {
		t.Fatalf("expected acceptable: %+v", p.Estimate)
	}
	if p.EffectiveBPS != 66560 {
		t.Fatalf("effective bps=%d want 66560", p.EffectiveBPS)
	}
	if p.RequiredBPS != 64000 {
		t.Fatalf("required bps=%d", p.RequiredBPS)
	}
	if e := p.BitrateErrorPct; e < -MaxBitrateErrorPct || e > MaxBitrateErrorPct {
		t.Fatalf("error pct=%f outside tolerance", e)
	}
	if p.PayloadRetention != 1.0 {
		t.Fatalf("retention=%f", p.PayloadRetention)
	}
}

func TestEvaluateRefusesLowTarget(t *testing.T) {
	// 64 kbps payload cannot fit under a 40 kbps target without dropping
	// payload. The planner must refuse, not silently shrink.
	_, err := Evaluate(Request{TargetBPS: 40000, BudgetMS: 1000}, sampleInput(), DefaultLimits())
	if err == nil {
		t.Fatal("expected refusal")
	}
	if !clock.HasKind(err, clock.ErrLimit) {
		t.Fatalf("want limit kind, got %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"target bitrate", "40000", "too low"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("refusal should mention %q: %s", want, msg)
		}
	}
}

func TestEvaluateRefusesShortBudget(t *testing.T) {
	in := Input{Samples: 4_000_000, PayloadBytes: 4_000_000, DurationNS: 20_000_000_000}
	_, err := Evaluate(Request{TargetBPS: 9_000_000, BudgetMS: 50}, in, DefaultLimits())
	if err == nil {
		t.Fatal("expected budget refusal")
	}
	if !strings.Contains(err.Error(), "budget") {
		t.Fatalf("refusal should name budget: %v", err)
	}
}

func TestEvaluateInvalidArgs(t *testing.T) {
	cases := []Request{
		{TargetBPS: 0, BudgetMS: 1000},
		{TargetBPS: 1 << 40, BudgetMS: 1000},
		{TargetBPS: 100000, BudgetMS: 0},
		{TargetBPS: 100000, BudgetMS: 10_000_000},
		{TargetBPS: 100000, BudgetMS: 1000, Concurrency: 99},
	}
	for _, c := range cases {
		_, err := Evaluate(c, sampleInput(), DefaultLimits())
		if err == nil || !clock.HasKind(err, clock.ErrLimit) {
			t.Fatalf("%+v: expected invalid-argument error, got %v", c, err)
		}
		if !strings.Contains(err.Error(), "invalid argument") {
			t.Fatalf("%+v: got %v", c, err)
		}
	}
}

func TestEvaluateEmptyInput(t *testing.T) {
	_, err := Evaluate(Request{TargetBPS: 100000, BudgetMS: 1000}, Input{}, DefaultLimits())
	if err == nil || !clock.HasKind(err, clock.ErrEmpty) {
		t.Fatalf("expected empty error, got %v", err)
	}
}

func TestParamsKeyStable(t *testing.T) {
	a := Params{TargetBPS: 64000, PayloadType: 96, SSRC: 1, ClockRate: 90000, PacketizeMS: 20, MaxPacketLen: 1200}
	b := a
	if a.ParamsKey() != b.ParamsKey() {
		t.Fatal("params key must be stable")
	}
	b.TargetBPS = 64100
	if a.ParamsKey() == b.ParamsKey() {
		t.Fatal("params key must change with target")
	}
}
