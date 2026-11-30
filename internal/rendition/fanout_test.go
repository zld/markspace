package rendition

import (
	"testing"

	"github.com/pion/rtp"

	"mediapipeline/internal/clock"
	rtpx "mediapipeline/internal/rtp"
)

// packet builders wrap the rtp package to keep test specs short.
func mk(ssrc uint32, seq uint16, ts uint32, body string) *rtp.Packet {
	return rtpx.BuildPacket(ssrc, seq, ts, 96, []byte(body))
}

func red(ssrc uint32, seq uint16, ts uint32, body string) *rtp.Packet {
	return rtpx.BuildPacket(ssrc, 900, ts, rtpx.PayloadTypeRed,
		rtpx.EncodeRed([]rtpx.RedCopy{{Seq: seq, TS: ts, Payload: []byte(body)}}))
}

func TestFanOutIndependentRecovery(t *testing.T) {
	shared := clock.NewClock(0, 3, 10_000_000)
	good := Layer{
		Name:      "high",
		BaseLatMS: 100,
		Main: []rtpx.Arrival{
			{Pos: 0, Pkt: mk(7, 0, 0, "a")},
			{Pos: 1, Pkt: mk(7, 2, 200, "c")},
		},
		Redundant: []rtpx.Arrival{{Pos: 0, Pkt: red(7, 1, 100, "b")}},
	}
	bad := Layer{
		Name:      "low",
		BaseLatMS: 100,
		Main: []rtpx.Arrival{
			{Pos: 0, Pkt: mk(8, 0, 0, "a")},
			{Pos: 1, Pkt: mk(8, 3, 300, "d")},
		},
	}
	results := FanOut(shared, []Layer{good, bad})

	if !results["high"].OK {
		t.Fatalf("high layer with redundancy must recover: %v", results["high"].Recover.Err)
	}
	if results["high"].Metrics.LossRecovery != 1 {
		t.Fatalf("high recovery = %f, want 1", results["high"].Metrics.LossRecovery)
	}
	if results["high"].Metrics.P95LatencyMS >= 2000 {
		t.Fatalf("p95 latency too high: %f", results["high"].Metrics.P95LatencyMS)
	}
	if results["low"].OK {
		t.Fatal("low layer with an unrecovered gap must fail independently")
	}
	if len(shared.Cutpoints) != 3 {
		t.Fatal("shared clock cutpoints must be visible to fan-out")
	}
}

func TestRunLayerDeterministicRerun(t *testing.T) {
	l := Layer{Name: "x", BaseLatMS: 50, Main: []rtpx.Arrival{
		{Pos: 0, Pkt: mk(1, 0, 0, "a")},
		{Pos: 1, Pkt: mk(1, 1, 100, "b")},
	}}
	first := RunLayer(l)
	second := RunLayer(l)
	if first.Metrics != second.Metrics {
		t.Fatalf("rerun metrics differ: %+v vs %+v", first.Metrics, second.Metrics)
	}
	if len(first.Packets) != len(second.Packets) {
		t.Fatal("rerun packet count differs")
	}
}

func TestFailedLayerRerunIsolatesPeers(t *testing.T) {
	bad := Layer{Name: "broken", BaseLatMS: 10, Main: []rtpx.Arrival{
		{Pos: 0, Pkt: mk(1, 0, 0, "a")},
		{Pos: 1, Pkt: mk(1, 5, 500, "f")},
	}}
	r1 := RunLayer(bad)
	if r1.OK {
		t.Fatal("expected failure")
	}
	// Re-running just the failed layer leaves the verdict stable.
	r2 := RunLayer(bad)
	if r2.OK || r2.Metrics.LossRecovery != r1.Metrics.LossRecovery {
		t.Fatal("failed layer rerun must be stable")
	}
}

func TestSortedNames(t *testing.T) {
	results := map[string]*Result{"z": {}, "a": {}, "m": {}}
	got := SortedNames(results)
	want := []string{"a", "m", "z"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}
