package fixture

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/zld/rtx/internal/clock"
	"github.com/zld/rtx/internal/container"
)

func parseSet(t *testing.T, dir string) map[string]container.Track {
	t.Helper()
	out := map[string]container.Track{}
	for _, name := range []string{NormalName, WrapName, BackwardName, RemuxName, ReplacedName} {
		a, err := container.ReadFile(filepath.Join(dir, name), container.DefaultLimits())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = a.Tracks[0]
	}
	return out
}

func TestWriteSetDeterministic(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	if _, err := WriteSet(d1); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteSet(d2); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{NormalName, WrapName, BackwardName, TruncatedName, RemuxName, ReplacedName} {
		b1, err := os.ReadFile(filepath.Join(d1, name))
		if err != nil {
			t.Fatal(err)
		}
		b2, err := os.ReadFile(filepath.Join(d2, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b1, b2) {
			t.Fatalf("%s is not deterministic", name)
		}
	}
}

func TestNormalIsVFR(t *testing.T) {
	dir := t.TempDir()
	if _, err := WriteSet(dir); err != nil {
		t.Fatal(err)
	}
	tr := parseSet(t, dir)[NormalName]
	durs := map[int64]bool{}
	var total int64
	for _, s := range tr.Samples {
		durs[s.DurationTicks] = true
		total += s.DurationTicks
	}
	if len(durs) < 2 {
		t.Fatalf("normal fixture is not variable-frame-rate: %v", durs)
	}
	if total != 45000 { // 0.5 s at 90 kHz
		t.Fatalf("normal duration ticks=%d", total)
	}
}

func TestWrapIsGenuine(t *testing.T) {
	dir := t.TempDir()
	WriteSet(dir)
	tr := parseSet(t, dir)[WrapName]
	sawBackwardRaw := false
	for i := 1; i < len(tr.Samples); i++ {
		if tr.Samples[i].RawDTSTicks < tr.Samples[i-1].RawDTSTicks {
			sawBackwardRaw = true
		}
	}
	if !sawBackwardRaw {
		t.Fatal("wrap fixture never crosses the 32-bit boundary")
	}
	// The timeline builder must expand it without error.
	tl, err := clock.BuildTimeline(clock.TrackInput{TrackID: tr.TrackID, Timescale: tr.Timescale,
		WrapBits: 32, RawDTS: rawOf(tr), Durations: dursOf(tr), Sizes: sizesOf(tr)})
	if err != nil {
		t.Fatal(err)
	}
	if !tl.Wrapped {
		t.Fatal("expected a wrap expansion")
	}
}

func TestBackwardIsRejected(t *testing.T) {
	dir := t.TempDir()
	WriteSet(dir)
	tr := parseSet(t, dir)[BackwardName]
	_, err := clock.BuildTimeline(clock.TrackInput{TrackID: tr.TrackID, Timescale: tr.Timescale,
		WrapBits: 32, RawDTS: rawOf(tr), Durations: dursOf(tr), Sizes: sizesOf(tr)})
	if err == nil || !clock.HasKind(err, clock.ErrBackward) {
		t.Fatalf("backward fixture must fail with backward kind, got %v", err)
	}
	e, _ := clock.AsError(err)
	if e.Sample != 7 || e.TrackID != 1 {
		t.Fatalf("backward error not localized: %+v", e)
	}
}

func TestTruncatedIsUnreadable(t *testing.T) {
	dir := t.TempDir()
	WriteSet(dir)
	_, err := container.ReadFile(filepath.Join(dir, TruncatedName), container.DefaultLimits())
	if err == nil || !clock.HasKind(err, clock.ErrTruncated) {
		t.Fatalf("truncated fixture must report truncation, got %v", err)
	}
}

func TestRemuxSameContentDifferentPackaging(t *testing.T) {
	dir := t.TempDir()
	WriteSet(dir)
	tracks := parseSet(t, dir)
	norm, rem := tracks[NormalName], tracks[RemuxName]
	if norm.TimingFingerprint != rem.TimingFingerprint {
		t.Fatal("remux should preserve timing")
	}
	if norm.LayoutFingerprint == rem.LayoutFingerprint {
		t.Fatal("remux should relocate the sample layout")
	}
	if len(norm.Samples) != len(rem.Samples) {
		t.Fatal("remux changed sample count")
	}
	for i := range norm.Samples {
		if !bytes.Equal(norm.Samples[i].Data, rem.Samples[i].Data) {
			t.Fatalf("remux changed payload at sample %d", i)
		}
	}
}

func TestReplacedDiffersInContent(t *testing.T) {
	dir := t.TempDir()
	WriteSet(dir)
	tracks := parseSet(t, dir)
	norm, rep := tracks[NormalName], tracks[ReplacedName]
	if norm.TimingFingerprint != rep.TimingFingerprint {
		t.Fatal("replaced fixture should keep the same timing shape")
	}
	same := true
	for i := range norm.Samples {
		if !bytes.Equal(norm.Samples[i].Data, rep.Samples[i].Data) {
			same = false
		}
	}
	if same {
		t.Fatal("replaced fixture must change payload bytes")
	}
}

func rawOf(tr container.Track) []uint64 {
	out := make([]uint64, len(tr.Samples))
	for i, s := range tr.Samples {
		out[i] = uint64(s.RawDTSTicks)
	}
	return out
}

func dursOf(tr container.Track) []uint64 {
	out := make([]uint64, len(tr.Samples))
	for i, s := range tr.Samples {
		out[i] = uint64(s.DurationTicks)
	}
	return out
}

func sizesOf(tr container.Track) []int64 {
	out := make([]int64, len(tr.Samples))
	for i, s := range tr.Samples {
		out[i] = s.Size
	}
	return out
}
