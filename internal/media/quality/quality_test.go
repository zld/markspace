package quality

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"archive-lab/internal/media"
)

// box builds a minimal ISOBMFF box: [size uint32][type 4 bytes][payload].
func box(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func writeMinimalMP4(t *testing.T, path string, samples []byte) {
	t.Helper()
	// ftyp: major_brand "iso5", minor_version 0x200, compatible "iso5","dash".
	ftypPayload := append([]byte("iso5"),
		0x00, 0x00, 0x02, 0x00,
		'i', 's', 'o', '5',
		'd', 'a', 's', 'h')
	// mfhd is a FullBox: version+flags (4 bytes) then sequence_number (4).
	mfhd := box("mfhd", []byte{0, 0, 0, 0, 0, 0, 0, 1})
	data := append(box("ftyp", ftypPayload), box("moof", mfhd)...)
	data = append(data, box("mdat", samples)...)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMeasureOnValidMP4(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seg.m4s")
	samples := make([]byte, 4096)
	for i := range samples {
		samples[i] = byte((i * 37) % 256)
	}
	writeMinimalMP4(t, path, samples)

	ref, err := ReadMDATSamples(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(ref) != len(samples) {
		t.Fatalf("sample length %d want %d", len(ref), len(samples))
	}

	psnr, lossless, n, err := Measure(path, 800000, media.NanoPerSecond*4)
	if err != nil || n != len(samples) {
		t.Fatalf("measure: %v n=%d", err, n)
	}
	if lossless || psnr < 35 || psnr > MaxReportablePSNR {
		t.Fatalf("unexpected psnr %.2f lossless=%v", psnr, lossless)
	}
}

func TestMeasureTruncatedMP4(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trunc.m4s")
	samples := make([]byte, 1024)
	writeMinimalMP4(t, path, samples)
	stat, _ := os.Stat(path)
	if err := os.Truncate(path, stat.Size()-10); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadMDATSamples(path); err == nil {
		t.Fatal("truncated MP4 accepted")
	}
}

func TestPSNRIdenticalIsCapped(t *testing.T) {
	plane := []byte{0, 128, 255, 64}
	v, lossless, err := PSNR(plane, append([]byte(nil), plane...))
	if err != nil || !lossless || v != MaxReportablePSNR {
		t.Fatalf("got %v %v %v", v, lossless, err)
	}
	if _, _, err := PSNR(plane, []byte{1}); err == nil {
		t.Fatal("length mismatch accepted")
	}
}

func TestSolveAndDigest(t *testing.T) {
	profiles := []SegmentProfile{
		{Seq: 0, SampleCount: 4096, DurationNanos: 4 * media.NanoPerSecond, ReferenceBytes: 4200},
		{Seq: 1, SampleCount: 4096, DurationNanos: 4 * media.NanoPerSecond, ReferenceBytes: 4200},
	}
	c := Constraints{TargetBps: 800000, MaxBps: 900000, MinPSNR: 35, BudgetMs: 5000}
	cfg, err := Solve(c, profiles)
	if err != nil {
		t.Fatal(err)
	}
	errPct := float64(cfg.ChosenBps-c.TargetBps) / float64(c.TargetBps) * 100
	if errPct < -5 || errPct > 5 || cfg.ChosenBps > cfg.MaxBps {
		t.Fatalf("rate plan out of bounds: chosen=%d err=%.3f%%", cfg.ChosenBps, errPct)
	}
	if cfg.Digest() == "" || cfg.Digest() != DigestConfig(cfg) {
		t.Fatal("config digest unstable")
	}
	cfg2, _ := Solve(c, profiles)
	if cfg2.Digest() != cfg.Digest() {
		t.Fatal("identical inputs must hash identically")
	}
}

func TestSolveInfeasible(t *testing.T) {
	profiles := []SegmentProfile{{Seq: 0, SampleCount: 100, DurationNanos: media.NanoPerSecond, ReferenceBytes: 1 << 20}}
	if _, err := Solve(Constraints{TargetBps: 800000, MaxBps: 10, MinPSNR: 35, BudgetMs: 5000}, profiles); !errors.Is(err, ErrInfeasible) {
		t.Fatalf("max<target: %v", err)
	}
	if _, err := Solve(Constraints{TargetBps: 800000, MaxBps: 900000, MinPSNR: 35, BudgetMs: 1}, profiles); !errors.Is(err, ErrInfeasible) {
		t.Fatalf("budget: %v", err)
	}
	if _, err := Solve(Constraints{TargetBps: 0, MaxBps: 0, MinPSNR: 35, BudgetMs: 5000}, profiles); err == nil {
		t.Fatal("zero target accepted")
	}
}
