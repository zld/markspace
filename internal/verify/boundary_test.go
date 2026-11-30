package verify

import (
	"testing"

	"mediapipeline/internal/clock"
	"mediapipeline/internal/model"
)

func TestAVSyncMS(t *testing.T) {
	video := []clock.NS{0, 1_000_000, 2_000_000, 3_000_000}
	audio := []clock.NS{500_000, 1_500_000, 2_500_000, 3_500_000}
	if got := AVSyncMS(video, audio); got != 0.5 {
		t.Fatalf("av sync = %fms, want 0.5", got)
	}
}

func TestAVSyncEmpty(t *testing.T) {
	if got := AVSyncMS(nil, nil); got != 0 {
		t.Fatalf("empty sync = %f, want 0", got)
	}
}

func TestAggregateWorstCase(t *testing.T) {
	r := Aggregate(
		0.4, 0.9, 800,
		map[string]float64{"high": 1, "low": 0.75},
		"selected-high",
		nil,
	)
	if r.LossRecovery != 0.75 {
		t.Fatalf("worst recovery = %f, want 0.75", r.LossRecovery)
	}
	if r.AVSyncMS != 0.4 || r.BoundaryMS != 0.9 || r.P95LatencyMS != 800 {
		t.Fatalf("metric aggregation wrong: %+v", r)
	}
	if r.ErrorCode != model.CodeOK {
		t.Fatalf("clean run error code = %s, want OK", r.ErrorCode)
	}
}

func TestAggregateErrorCode(t *testing.T) {
	errs := []*model.MediaError{model.NewError(model.CodeBoundaryDrift, "low", 7, "drift")}
	r := Aggregate(0, 0, 0, map[string]float64{"low": 0}, "x", errs)
	if r.ErrorCode != model.CodeBoundaryDrift {
		t.Fatalf("error code = %s", r.ErrorCode)
	}
}

func TestDigestDeterministic(t *testing.T) {
	mk := func() *BoundaryReport {
		return Aggregate(0.5, 0.5, 500, map[string]float64{"a": 1}, "reason", nil)
	}
	d1, err := Digest(mk())
	if err != nil {
		t.Fatal(err)
	}
	d2, err := Digest(mk())
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 || len(d1) != 64 {
		t.Fatalf("digest must be stable 32-byte hex, got %s and %s", d1, d2)
	}
}

func TestDigestChangesWithContent(t *testing.T) {
	base := Aggregate(0.5, 0.5, 500, map[string]float64{"a": 1}, "r", nil)
	other := Aggregate(0.6, 0.5, 500, map[string]float64{"a": 1}, "r", nil)
	d1, _ := Digest(base)
	d2, _ := Digest(other)
	if d1 == d2 {
		t.Fatal("different reports must hash differently")
	}
}

func TestStableDigestOrderIndependent(t *testing.T) {
	a := StableDigest([]string{"x", "y", "z"})
	b := StableDigest([]string{"z", "y", "x"})
	if a != b {
		t.Fatal("stable digest must ignore input order")
	}
}
