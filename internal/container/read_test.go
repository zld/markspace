package container

import (
	"bytes"
	"os"
	"testing"

	"github.com/zld/rtx/internal/clock"
	"github.com/zld/rtx/internal/fixture"
)

func gen(t *testing.T, o fixture.Opts) []byte {
	t.Helper()
	b, err := fixture.Render(o)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func readBytes(t *testing.T, b []byte) (*Asset, error) {
	t.Helper()
	return Read(bytes.NewReader(b), int64(len(b)), DefaultLimits())
}

func TestParseStaticVFR(t *testing.T) {
	b := gen(t, fixture.Opts{
		Timescale: 90000,
		Durations: []uint32{3000, 3000, 6000, 9000, 3000},
		PTSSkew:   []int32{0, 0, 0, 0, 0},
		FastStart: true,
	})
	a, err := readBytes(t, b)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Tracks) != 1 {
		t.Fatalf("tracks=%d", len(a.Tracks))
	}
	tr := a.Tracks[0]
	if tr.Timescale != 90000 {
		t.Fatalf("timescale=%d", tr.Timescale)
	}
	if len(tr.Samples) != 5 {
		t.Fatalf("samples=%d", len(tr.Samples))
	}
	wantDur := []int64{3000, 3000, 6000, 9000, 3000}
	for i, s := range tr.Samples {
		if s.DurationTicks != wantDur[i] {
			t.Fatalf("sample %d duration=%d", i, s.DurationTicks)
		}
		if s.Size != int64(len(s.Data)) || s.Size == 0 {
			t.Fatalf("sample %d size=%d data=%d", i, s.Size, len(s.Data))
		}
	}
	// Payload bytes must round-trip exactly.
	want := fixture.PayloadFor(1, 3, int(tr.Samples[3].Size))
	if !bytes.Equal(tr.Samples[3].Data, want) {
		t.Fatal("sample payload mismatch")
	}
}

func TestParseMoovBeforeMdat(t *testing.T) {
	for _, fast := range []bool{true, false} {
		b := gen(t, fixture.Opts{Durations: []uint32{1000, 2000, 1500}, FastStart: fast})
		a, err := readBytes(t, b)
		if err != nil {
			t.Fatalf("faststart=%v: %v", fast, err)
		}
		for i, s := range a.Tracks[0].Samples {
			want := fixture.PayloadFor(1, i, int(s.Size))
			if !bytes.Equal(s.Data, want) {
				t.Fatalf("faststart=%v sample %d payload mismatch", fast, i)
			}
		}
	}
}

func TestParseFragmented(t *testing.T) {
	b := gen(t, fixture.Opts{
		Timescale:  90000,
		Durations:  []uint32{3000, 3000, 3000, 3000},
		Fragmented: true,
	})
	a, err := readBytes(t, b)
	if err != nil {
		t.Fatal(err)
	}
	tr := a.Tracks[0]
	if !tr.Fragmented || len(tr.Samples) != 4 {
		t.Fatalf("fragmented=%v samples=%d", tr.Fragmented, len(tr.Samples))
	}
	for i, s := range tr.Samples {
		if s.RawDTSTicks != int64(i*3000) {
			t.Fatalf("sample %d raw dts=%d", i, s.RawDTSTicks)
		}
		if !s.IsSync {
			t.Fatalf("sample %d should be sync", i)
		}
	}
}

func TestParseTruncated(t *testing.T) {
	full := gen(t, fixture.Opts{Durations: []uint32{3000, 3000, 3000, 3000}, FastStart: true})
	for _, cut := range []int{20, 60, len(full) - 100} {
		if cut >= len(full) {
			continue
		}
		_, err := readBytes(t, full[:cut])
		if err == nil {
			t.Fatalf("cut=%d: expected truncation error", cut)
		}
		if !clock.HasKind(err, clock.ErrTruncated) {
			t.Fatalf("cut=%d: want truncated, got %v", cut, err)
		}
	}
}

func TestParseLimits(t *testing.T) {
	b := gen(t, fixture.Opts{Durations: []uint32{1000, 1000, 1000}})
	lim := DefaultLimits()
	lim.MaxFileBytes = 16
	if _, err := Read(bytes.NewReader(b), int64(len(b)), lim); !clock.HasKind(err, clock.ErrLimit) {
		t.Fatalf("expected limit, got %v", err)
	}
	lim = DefaultLimits()
	lim.MaxSamples = 2
	if _, err := Read(bytes.NewReader(b), int64(len(b)), lim); !clock.HasKind(err, clock.ErrLimit) {
		t.Fatalf("expected sample limit, got %v", err)
	}
}

func TestDigestStability(t *testing.T) {
	o := fixture.Opts{Durations: []uint32{3000, 6000, 3000}, FastStart: true}
	raw1 := gen(t, o)
	raw2 := gen(t, o)
	a1, err := readBytes(t, raw1)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := readBytes(t, raw2)
	if err != nil {
		t.Fatal(err)
	}
	d1, err := Compute(a1, raw1)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := Compute(a2, raw2)
	if err != nil {
		t.Fatal(err)
	}
	if d1.Content != d2.Content || d1.Container != d2.Container {
		t.Fatalf("digests unstable: %+v %+v", d1, d2)
	}
	if d1.TrackContent[1] == "" {
		t.Fatal("missing per-track content digest")
	}
}

func TestDigestRemuxLayoutOnly(t *testing.T) {
	base := fixture.Opts{Durations: []uint32{3000, 6000, 3000}, FastStart: false}
	rawFast := gen(t, base)
	base.FastStart = true
	rawMdat := gen(t, base)

	a1, err := readBytes(t, rawFast)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := readBytes(t, rawMdat)
	if err != nil {
		t.Fatal(err)
	}
	d1, _ := Compute(a1, rawFast)
	d2, _ := Compute(a2, rawMdat)
	if d1.Container == d2.Container {
		t.Fatal("container digest must change on remux")
	}
	if d1.Content != d2.Content {
		t.Fatal("content digest must be stable across remux")
	}
	if d1.TrackLayout[1] == d2.TrackLayout[1] {
		t.Fatal("layout fingerprint should change when offsets move")
	}
	if d1.TrackTiming[1] != d2.TrackTiming[1] {
		t.Fatal("timing fingerprint should survive a remux")
	}
}

func TestDigestContentChange(t *testing.T) {
	o := fixture.Opts{Durations: []uint32{3000, 3000}, FastStart: true}
	raw1 := gen(t, o)
	a1, _ := readBytes(t, raw1)
	d1, _ := Compute(a1, raw1)

	o.Payload = [][]byte{fixture.PayloadFor(1, 0, 40), make([]byte, 50)}
	raw2 := gen(t, o)
	a2, _ := readBytes(t, raw2)
	d2, _ := Compute(a2, raw2)
	if d1.Content == d2.Content {
		t.Fatal("content digest must change when payload changes")
	}
}

func TestReadFileMissing(t *testing.T) {
	if _, err := ReadFile("/nonexistent/nope.mp4", DefaultLimits()); err == nil {
		t.Fatal("expected error")
	}
	if _, err := os.Stat("/nonexistent"); err == nil {
		t.Fatal("unexpected")
	}
}
