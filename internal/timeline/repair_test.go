package timeline

import (
	"testing"

	"mediarepair/internal/model"
	"mediarepair/internal/segment"
)

var base90k = model.Timebase{Num: 1, Den: 90000}

func seg(id string, modulus uint64, dts ...int64) *segment.TrackData {
	td := &segment.TrackData{TrackID: id, Source: id + ".seg", Base: base90k, Modulus: modulus}
	for i, d := range dts {
		in := model.Instant{Ticks: d, Base: base90k}
		td.Samples = append(td.Samples, segment.Sample{DTS: in, PTS: in, Position: int64(i * 188), Index: i})
	}
	return td
}

func declared(ticks int64) []model.Instant {
	return []model.Instant{{Ticks: ticks, Base: base90k}}
}

func opts() Options {
	return Options{JumpThreshold: model.Instant{Ticks: 180000, Base: base90k}} // 2s
}

func TestNoRepairNeeded(t *testing.T) {
	segs := []*segment.TrackData{seg("a", 0, 0, 3000, 6000), seg("b", 0, 9000, 12000, 15000)}
	out, rep, err := RepairTracks(segs, []model.Instant{declared(0)[0], declared(0)[0]}, opts())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Repairs) != 0 || len(rep.Unverifiable) != 0 {
		t.Fatalf("unexpected repairs: %+v", rep)
	}
	if out[1].Samples[0].DTS.Ticks != 9000 {
		t.Fatalf("modified unbroken track: %d", out[1].Samples[0].DTS.Ticks)
	}
}

func TestBackwardRepair(t *testing.T) {
	// segment b starts 3000 ticks before a ends (a ends at 9000).
	segs := []*segment.TrackData{seg("a", 0, 0, 3000, 6000), seg("b", 0, 5000, 8000, 11000)}
	out, rep, err := RepairTracks(segs, make([]model.Instant, 2), opts())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Repairs) != 1 || rep.Repairs[0].Kind != KindBackward {
		t.Fatalf("repairs=%+v", rep.Repairs)
	}
	r := rep.Repairs[0]
	if r.Original.Ticks != 5000 || r.Repaired.Ticks != 9000 || r.Offset.Ticks != 4000 {
		t.Fatalf("repair=%+v", r)
	}
	if r.Position != 0 {
		t.Fatalf("position=%d", r.Position)
	}
	if out[1].Samples[0].DTS.Ticks != 9000 || out[1].Samples[0].RawDTS.Ticks != 5000 {
		t.Fatalf("track not shifted or raw lost: %+v", out[1].Samples[0])
	}
}

func TestJumpRepair(t *testing.T) {
	// gap of 10s (> 2s threshold) after a ends at 9000.
	segs := []*segment.TrackData{seg("a", 0, 0, 3000, 6000), seg("b", 0, 909000, 912000, 915000)}
	_, rep, err := RepairTracks(segs, make([]model.Instant, 2), opts())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Jumps != 1 || len(rep.Repairs) != 1 || rep.Repairs[0].Kind != KindJump {
		t.Fatalf("rep=%+v", rep)
	}
	if rep.Repairs[0].Offset.Ticks != 9000-909000 {
		t.Fatalf("offset=%d", rep.Repairs[0].Offset.Ticks)
	}
}

func TestWrapRepair32(t *testing.T) {
	// 32-bit reference clock wraps between samples.
	segs := []*segment.TrackData{seg("ref", 1<<32, 0xfffffff0, 0x00000010, 0x00000030)}
	out, rep, err := RepairTracks(segs, make([]model.Instant, 1), opts())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Repairs) != 1 || rep.Repairs[0].Kind != KindWrap {
		t.Fatalf("repairs=%+v", rep.Repairs)
	}
	r := rep.Repairs[0]
	if r.Original.Ticks != 0x10 || r.Repaired.Ticks != 0x10+(1<<32) {
		t.Fatalf("repair=%+v", r)
	}
	if out[0].Samples[2].DTS.Ticks != 0x30+(1<<32) {
		t.Fatalf("sample not unwrapped: %d", out[0].Samples[2].DTS.Ticks)
	}
	if out[0].Samples[2].RawDTS.Ticks != 0x30 {
		t.Fatalf("raw value lost: %d", out[0].Samples[2].RawDTS.Ticks)
	}
}

func TestUnverifiable(t *testing.T) {
	// single-sample segments without declared durations: boundary unknown.
	segs := []*segment.TrackData{seg("a", 0, 0), seg("b", 0, 5000)}
	_, rep, err := RepairTracks(segs, make([]model.Instant, 2), opts())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Unverifiable) != 2 {
		t.Fatalf("unverifiable=%v", rep.Unverifiable)
	}
	if len(rep.Repairs) != 0 {
		t.Fatalf("silent concatenation happened: %+v", rep.Repairs)
	}
}
