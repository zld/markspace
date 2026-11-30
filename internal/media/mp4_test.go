package media

import (
	"os"
	"path/filepath"
	"testing"

	"mediad/internal/errorsx"
)

const testTS = uint32(1000)

func writeSeg(t *testing.T, dir, name string, seq uint32, baseTime uint64, sizes []uint32) string {
	t.Helper()
	data, err := WriteFMp4Segment(FragmentSpec{
		SequenceNumber: seq,
		BaseDecodeTime: baseTime,
		Timescale:      testTS,
		SampleDuration: 1000, // 1s per sample at 1000Hz
		SampleSizes:    sizes,
	})
	if err != nil {
		t.Fatalf("write segment: %v", err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	return p
}

func TestScanMP4Roundtrip(t *testing.T) {
	dir := t.TempDir()
	p := writeSeg(t, dir, "seg-1.m4s", 1, 0, []uint32{40, 60, 50})
	rep, err := ScanMP4(p, 1, testTS, 1<<20, 10_000_000_000)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if rep.MoofCount != 1 || len(rep.Samples) != 3 {
		t.Fatalf("structure wrong: %+v", rep)
	}
	if rep.BaseDecodeNanos != 0 || rep.TotalDuration != 3_000_000_000 {
		t.Fatalf("timing wrong: base=%d total=%d", rep.BaseDecodeNanos, rep.TotalDuration)
	}
	wantStarts := []int64{0, 1_000_000_000, 2_000_000_000}
	for i, sm := range rep.Samples {
		if sm.StartNanos != wantStarts[i] || sm.DurationNanos != 1_000_000_000 {
			t.Fatalf("sample %d timing wrong: %+v", i, sm)
		}
	}
	if rep.PayloadBytes != 150 {
		t.Fatalf("mdat payload = %d, want 150", rep.PayloadBytes)
	}
}

func TestScanMP4TruncatedBox(t *testing.T) {
	dir := t.TempDir()
	p := writeSeg(t, dir, "seg-bad.m4s", 1, 0, []uint32{40, 60})
	good, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, TruncateBox(good, 12), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = ScanMP4(p, 4, testTS, 1<<20, 10_000_000_000)
	se, ok := errorsx.AsError(err)
	if !ok || (se.Category != errorsx.CatTruncatedBox) {
		t.Fatalf("want truncated_box, got %v", err)
	}
	if se.Segment != 4 || se.Path != p {
		t.Fatalf("error positioning lost: %+v", se)
	}
}

func TestScanMP4OversizedBox(t *testing.T) {
	dir := t.TempDir()
	p := writeSeg(t, dir, "seg-oversize.m4s", 1, 0, []uint32{40})
	good, _ := os.ReadFile(p)
	if err := os.WriteFile(p, CorruptBoxSize(good), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ScanMP4(p, 2, testTS, 1<<20, 10_000_000_000)
	if !errorsx.Is(err, errorsx.CatTruncatedBox) {
		t.Fatalf("want boundary/truncation error, got %v", err)
	}
}

func TestScanMP4FileLimit(t *testing.T) {
	dir := t.TempDir()
	p := writeSeg(t, dir, "seg.m4s", 1, 0, []uint32{40})
	_, err := ScanMP4(p, 1, testTS, 32, 10_000_000_000)
	if !errorsx.Is(err, errorsx.CatLimitExceeded) {
		t.Fatalf("want limit_exceeded, got %v", err)
	}
}

func TestScanMP4Missing(t *testing.T) {
	_, err := ScanMP4(filepath.Join(t.TempDir(), "nope.m4s"), 9, testTS, 1<<20, 10_000_000_000)
	if !errorsx.Is(err, errorsx.CatMissingSegment) {
		t.Fatalf("want missing_segment, got %v", err)
	}
}
