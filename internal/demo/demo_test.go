package demo

import (
	"context"
	"testing"
)

func TestRunCleanAndCorrupt(t *testing.T) {
	clean := t.TempDir()
	sum, code := Run(context.Background(), Options{Seed: 17, Work: clean})
	if code != 0 || sum.Errors != 0 {
		t.Fatalf("clean run code=%d errors=%d faults=%v", code, sum.Errors, sum.Faults)
	}
	if sum.AlignmentError > 1 {
		t.Fatalf("alignment error %d exceeds tolerance", sum.AlignmentError)
	}
	if sum.PeakDBFS > 0 || sum.PeakDBFS < -144 {
		t.Fatalf("peak dBFS %v not finite and in range", sum.PeakDBFS)
	}
	if sum.PixelMean < 0 || sum.PixelMean > 255 {
		t.Fatalf("pixel mean %v out of range", sum.PixelMean)
	}

	bad := t.TempDir()
	badSum, code := Run(context.Background(), Options{
		Seed: 17, Work: bad,
		Corrupt: []string{"truncate", "index-duplicate", "subtitle-offset"},
	})
	if code != 2 {
		t.Fatalf("corrupt run exit = %d, want 2", code)
	}
	kinds := map[string]int{}
	for _, f := range badSum.Faults {
		kinds[string(f.Kind)]++
	}
	if kinds["truncated-segment"] < 1 || kinds["index-duplicate"] < 1 || kinds["alignment-exceeds-tolerance"] < 1 {
		t.Fatalf("expected three located defects, got %v", kinds)
	}
}

func TestRunDeterministicHashes(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	sa, _ := Run(context.Background(), Options{Seed: 17, Work: a})
	sb, _ := Run(context.Background(), Options{Seed: 17, Work: b})
	if sa.SHA256 != sb.SHA256 || len(sa.SHA256) != 64 {
		t.Fatalf("video hashes differ: %q vs %q", sa.SHA256, sb.SHA256)
	}
}

func TestRunRecoveryAndRepublish(t *testing.T) {
	dir := t.TempDir()
	if _, code := Run(context.Background(), Options{Seed: 17, Work: dir, CrashAfter: "after-artifact"}); code != 3 {
		t.Fatalf("crash run exit = %d, want 3", code)
	}
	sum, code := Run(context.Background(), Options{Seed: 17, Work: dir})
	if code != 0 {
		t.Fatalf("recovery exit = %d faults=%v", code, sum.Faults)
	}
	if sum.Reused == 0 || sum.Republished != 0 || sum.Unrecorded != 0 {
		t.Fatalf("recovery counters reused=%d republished=%d unrecorded=%d", sum.Reused, sum.Republished, sum.Unrecorded)
	}
	if sum.Store.Duplicates != 0 {
		t.Fatalf("duplicates published: %+v", sum.Store)
	}
}
