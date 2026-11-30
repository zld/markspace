package segment

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediarepair/internal/fixture"
)

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseTS(t *testing.T) {
	data := fixture.MarshalTS([]fixture.TSSample{
		{PTS: 90000, DTS: 90000},
		{PTS: 93600, DTS: 93600},
	})
	p := writeFile(t, "seg.ts", data)
	td, err := ParseTS(p, "v")
	if err != nil {
		t.Fatal(err)
	}
	if len(td.Samples) != 2 {
		t.Fatalf("samples=%d, want 2", len(td.Samples))
	}
	if td.Samples[0].PTS.Ticks != 90000 || td.Samples[1].DTS.Ticks != 93600 {
		t.Fatalf("bad ticks: %+v", td.Samples)
	}
	if td.Base.Den != 90000 || td.Modulus != 1<<33 {
		t.Fatalf("base=%v modulus=%d", td.Base, td.Modulus)
	}
	if td.Samples[1].Position != int64(3*188) {
		t.Fatalf("position=%d, want %d", td.Samples[1].Position, 3*188)
	}
}

func TestParseTSTruncated(t *testing.T) {
	data := fixture.MarshalTS([]fixture.TSSample{{PTS: 1, DTS: 1}})
	p := writeFile(t, "seg.ts", data[:len(data)-37])
	_, err := ParseTS(p, "v")
	if err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("want truncated error, got %v", err)
	}
	wantOff := int64(len(data) - 188)
	if !strings.Contains(err.Error(), "offset="+itoa(wantOff)) {
		t.Fatalf("error missing offset %d: %v", wantOff, err)
	}
}

func TestParseTSBadSync(t *testing.T) {
	data := fixture.MarshalTS([]fixture.TSSample{{PTS: 1, DTS: 1}})
	data[188] = 0x00
	p := writeFile(t, "seg.ts", data)
	if _, err := ParseTS(p, "v"); err == nil || !strings.Contains(err.Error(), "sync") {
		t.Fatalf("want sync error, got %v", err)
	}
}

func TestParseFMP4(t *testing.T) {
	data, err := fixture.MarshalFMP4(fixture.FMP4Params{
		Timescale: 90000, TrackID: 1, Tfdt: 180000,
		Durations: []uint32{3000, 3000, 3000},
		CTS:       []int32{0, 0, 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := writeFile(t, "seg.m4s", data)
	td, err := ParseFMP4(p, "v1")
	if err != nil {
		t.Fatal(err)
	}
	if len(td.Samples) != 3 {
		t.Fatalf("samples=%d, want 3", len(td.Samples))
	}
	if td.Samples[0].DTS.Ticks != 180000 || td.Samples[2].DTS.Ticks != 186000 {
		t.Fatalf("bad dts: %+v", td.Samples)
	}
	if td.Base.Den != 90000 {
		t.Fatalf("base=%v", td.Base)
	}
}

func TestParseFMP4Truncated(t *testing.T) {
	data, err := fixture.MarshalFMP4(fixture.FMP4Params{
		Timescale: 90000, TrackID: 1, Tfdt: 0, Durations: []uint32{3000},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := writeFile(t, "seg.m4s", data[:len(data)-10])
	if _, err := ParseFMP4(p, "v1"); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("want truncated error, got %v", err)
	}
}

func TestParseRTPReference(t *testing.T) {
	data, err := fixture.MarshalRTPRef([]uint32{0xfffffff0, 0x00000010})
	if err != nil {
		t.Fatal(err)
	}
	p := writeFile(t, "ref.rtp", data)
	td, err := ParseRTPReference(p, "refclk")
	if err != nil {
		t.Fatal(err)
	}
	if len(td.Samples) != 2 || td.Modulus != 1<<32 {
		t.Fatalf("samples=%d modulus=%d", len(td.Samples), td.Modulus)
	}
	if td.Samples[0].PTS.Ticks != 0xfffffff0 || td.Samples[1].PTS.Ticks != 0x10 {
		t.Fatalf("bad timestamps: %+v", td.Samples)
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
