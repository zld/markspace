package quality

import (
	"math"
	"testing"

	"mediad/internal/errorsx"
	"mediad/internal/media"
)

func TestBitrateDeviation(t *testing.T) {
	// 200_000 bytes over 2 s = 800_000 bps exactly.
	rep, err := Bitrate(200_000, 2_000_000_000, 800_000)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ActualBps != 800_000 || rep.DeviationPct != 0 {
		t.Fatalf("exact bitrate wrong: %+v", rep)
	}
	// 203_000 bytes over 2 s => 812_000 bps => +1.5%.
	rep2, err := Bitrate(203_000, 2_000_000_000, 800_000)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.ActualBps != 812_000 || math.Abs(rep2.DeviationPct-1.5) > 0.001 {
		t.Fatalf("deviation wrong: %+v", rep2)
	}
	if _, err := Bitrate(1, 0, 800_000); !errorsx.Is(err, errorsx.CatInvalidDuration) {
		t.Fatalf("want invalid_duration, got %v", err)
	}
}

func mkFrame(w, h int, fill func(x, y int) uint8) Frame {
	f := Frame{Width: w, Height: h, Y: make([]byte, w*h)}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			f.Y[y*w+x] = fill(x, y)
		}
	}
	return f
}

func TestPSNR(t *testing.T) {
	ref := mkFrame(16, 16, func(x, y int) uint8 { return uint8((x*7 + y*3) % 256) })
	same := mkFrame(16, 16, func(x, y int) uint8 { return uint8((x*7 + y*3) % 256) })
	v, err := PSNR(ref, same)
	if err != nil || !math.IsInf(v, 1) {
		t.Fatalf("identical frames must be +Inf, got %v err=%v", v, err)
	}
	if FinitePSNR(v) != MaxPSNRdB {
		t.Fatal("infinite PSNR not capped")
	}
	// One unit difference per pixel: MSE=1 => PSNR = 10*log10(65025).
	noisy := mkFrame(16, 16, func(x, y int) uint8 { return uint8((x*7+y*3)%256) + 1 })
	v2, err := PSNR(ref, noisy)
	if err != nil {
		t.Fatal(err)
	}
	want := 10 * math.Log10(65025)
	if math.Abs(v2-want) > 0.001 || v2 < 35 {
		t.Fatalf("PSNR got %v want %v", v2, want)
	}
	other := Frame{Width: 8, Height: 8, Y: make([]byte, 64)}
	if _, err := PSNR(ref, other); !errorsx.Is(err, errorsx.CatMalformed) {
		t.Fatalf("size mismatch must be malformed, got %v", err)
	}
}

func TestAlignment(t *testing.T) {
	samples := []AlignmentSample{
		{SegmentIndex: 1, PlaylistStartNs: 0, SampleStartNs: 0},
		{SegmentIndex: 2, PlaylistStartNs: 2_000_000, SampleStartNs: 2_000_500},
		{SegmentIndex: 3, PlaylistStartNs: 4_000_000, SampleStartNs: 3_999_000},
	}
	al, err := Alignment(samples)
	if err != nil {
		t.Fatal(err)
	}
	if len(al.PerBoundaryMs) != 3 || al.MaxMs != 0.001 {
		t.Fatalf("alignment wrong: %+v", al)
	}
	// Sub-millisecond diff must report below 1 ms.
	if al.MaxMs >= 1 {
		t.Fatalf("alignment %v exceeds 1ms", al)
	}
}

func TestBuildReportEndToEnd(t *testing.T) {
	scans := []*media.SegmentReport{
		{PayloadBytes: 100_000, TotalDuration: 1_000_000_000},
		{PayloadBytes: 100_000, TotalDuration: 1_000_000_000},
	}
	ref := mkFrame(8, 8, func(x, y int) uint8 { return uint8(x + y) })
	got := mkFrame(8, 8, func(x, y int) uint8 { return uint8(x + y) })
	rep, err := BuildReport(800_000, SegmentPayloadBytes(scans), WindowNanos(scans),
		[][2]Frame{{ref, got}},
		[]AlignmentSample{{SegmentIndex: 1, PlaylistStartNs: 0, SampleStartNs: 0}})
	if err != nil {
		t.Fatal(err)
	}
	if rep.TargetBps != 800_000 || rep.ActualBps != 800_000 || rep.DeviationPct != 0 {
		t.Fatalf("bitrate metrics wrong: %+v", rep)
	}
	if rep.PSNRdB != MaxPSNRdB || rep.AlignmentMs != 0 {
		t.Fatalf("psnr/alignment wrong: %+v", rep)
	}
}
