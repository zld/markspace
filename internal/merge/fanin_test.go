package merge

import (
	"testing"

	"github.com/pion/rtp"

	"mediapipeline/internal/clock"
	rtpx "mediapipeline/internal/rtp"
)

// view builds packets whose RTP timestamps map to the given nanosecond grid
// at 90kHz: each packet advances 90 ticks = 1ms.
func view(name string, rate uint32, startTS uint32, count int) LayerView {
	ps := make([]*rtp.Packet, count)
	for i := 0; i < count; i++ {
		ps[i] = rtpx.BuildPacket(1, uint16(i), startTS+uint32(i*90), 96, []byte("x"))
	}
	start := clock.RTPToNS(uint64(startTS), rate)
	end := clock.RTPToNS(uint64(startTS+uint32((count-1)*90)), rate)
	return LayerView{Name: name, ClockRate: rate, Packets: ps, StartNS: start, EndNS: end}
}

func TestFanInAligned(t *testing.T) {
	shared := clock.NewClock(0, 3, 1_000_000)
	views := []LayerView{view("high", 90000, 0, 100), view("low", 90000, 0, 100)}
	a := FanIn(shared, views)
	if !a.OK {
		t.Fatalf("aligned layers must pass: %+v", a.BoundaryErrors)
	}
	if a.MaxDriftMS > 1 {
		t.Fatalf("boundary drift %fms over 1ms", a.MaxDriftMS)
	}
}

func TestFanInStartDriftFails(t *testing.T) {
	shared := clock.NewClock(0, 2, 1_000_000)
	// Second layer starts 5ms late (450 ticks @90kHz).
	views := []LayerView{view("high", 90000, 0, 100), view("low", 90000, 450, 100)}
	a := FanIn(shared, views)
	if a.OK {
		t.Fatal("5ms start drift must fail the 1ms gate")
	}
	if a.BoundaryErrors[0].Err.Code == "" || a.BoundaryErrors[0].Layer != "low" {
		t.Fatalf("error must name the layer: %+v", a.BoundaryErrors)
	}
	if len(a.BoundaryErrors[0].Positions) == 0 {
		t.Fatal("error must retain input positions")
	}
}

func TestFanInSubMillisecondPasses(t *testing.T) {
	shared := clock.NewClock(0, 1, 1_000_000)
	// 45 ticks @90kHz = 0.5ms, within tolerance.
	views := []LayerView{view("high", 90000, 0, 100), view("low", 90000, 45, 100)}
	a := FanIn(shared, views)
	if !a.OK {
		t.Fatalf("0.5ms drift must pass: %+v", a.BoundaryErrors)
	}
}

func TestFanInEmpty(t *testing.T) {
	a := FanIn(clock.NewClock(0, 1, 1_000_000), nil)
	if a.OK || a.BoundaryErrors[0].Err == nil {
		t.Fatal("empty fan-in must fail")
	}
}

func TestFanInCutpointDrift(t *testing.T) {
	// Two cutpoints: index 1 lands at 5ms where the second layer has a gap.
	shared := clock.NewClock(0, 2, 5_000_000)
	base := view("high", 90000, 0, 20) // packets at 0..19ms, one near 5ms
	// Second layer keeps aligned start/end but has no packet within 2ms of
	// the 5ms cutpoint: packets jump from 3ms to 7ms.
	shifted := view("low", 90000, 0, 20)
	shifted.Packets = nil
	for i := 0; i < 4; i++ {
		shifted.Packets = append(shifted.Packets,
			rtpx.BuildPacket(1, uint16(i), uint32(i*90), 96, []byte("x")))
	}
	for i := 7; i < 20; i++ {
		shifted.Packets = append(shifted.Packets,
			rtpx.BuildPacket(1, uint16(i), uint32(i*90), 96, []byte("x")))
	}
	a := FanIn(shared, []LayerView{base, shifted})
	if a.OK {
		t.Fatal("cutpoint drift beyond 1ms must fail")
	}
	found := false
	for _, be := range a.BoundaryErrors {
		if be.Err.Code == "ERR_BOUNDARY_DRIFT" && be.Layer == "cutpoint:1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("want a cutpoint-0 boundary error, got %+v", a.BoundaryErrors)
	}
}
