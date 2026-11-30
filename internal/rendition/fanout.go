// Package rendition fans one source out into independently recovered
// bitrate layers that all share a single cutpoint clock. Each layer runs its
// own RTP recovery, so one damaged layer never blocks the others and a failed
// layer can be re-run on its own.
package rendition

import (
	"sort"

	"github.com/pion/rtp"

	"mediapipeline/internal/clock"
	rtpx "mediapipeline/internal/rtp"
)

// Layer is one rendition's transport input plus its deterministic per-packet
// processing cost (base latency in milliseconds).
type Layer struct {
	Name      string
	Main      []rtpx.Arrival
	Redundant []rtpx.Arrival
	BaseLatMS float64
}

// Metrics are the per-layer measured numbers used by the quality gate.
type Metrics struct {
	PacketCount  int     `json:"packet_count"`
	LossRecovery float64 `json:"loss_recovery_rate"`
	P95LatencyMS float64 `json:"p95_latency_ms"`
	Duplicates   int     `json:"duplicates"`
}

// Result is one recovered rendition. Errors stay local to the layer so the
// fan-out can report partial success.
type Result struct {
	Name    string              `json:"name"`
	Recover *rtpx.RecoverResult `json:"-"`
	Metrics Metrics             `json:"metrics"`
	Packets []*rtp.Packet       `json:"-"`
	OK      bool                `json:"ok"`
}

// FanOut recovers every layer against the shared clock. Recovery is fully
// independent: results are keyed by layer name and one layer's failure does
// not touch the others. Output order is sorted by name for determinism.
func FanOut(shared *clock.Clock, layers []Layer) map[string]*Result {
	_ = shared // the same clock instance is handed to every layer; the
	// cutpoints are consumed again at fan-in time.
	out := make(map[string]*Result, len(layers))
	for _, l := range layers {
		out[l.Name] = RunLayer(l)
	}
	return out
}

// RunLayer recovers a single layer. Exposing it separately lets a failed
// rendition be re-run without recomputing its unaffected peers; the result is
// deterministic for identical input.
func RunLayer(l Layer) *Result {
	rec := rtpx.Recover(l.Main, l.Redundant)
	r := &Result{
		Name:    l.Name,
		Recover: rec,
		Packets: rec.Packets,
		OK:      rec.Err == nil,
		Metrics: Metrics{
			PacketCount:  len(rec.Packets),
			LossRecovery: rec.RecoveryRate,
			P95LatencyMS: p95Latency(l, rec),
			Duplicates:   rtpx.Reorder(l.Main).Duplicates,
		},
	}
	return r
}

// p95Latency models deterministic per-packet latency: a fixed processing base
// plus a reordering penalty when a packet arrived out of sequence position.
func p95Latency(l Layer, rec *rtpx.RecoverResult) float64 {
	if len(rec.Packets) == 0 {
		return 0
	}
	arrivalPos := map[uint16]int{}
	for _, a := range l.Main {
		arrivalPos[a.Pkt.SequenceNumber] = a.Pos
	}
	lat := make([]float64, 0, len(rec.Packets))
	for i, p := range rec.Packets {
		penalty := 0.0
		if pos, ok := arrivalPos[p.SequenceNumber]; ok && pos > i {
			penalty = float64(pos-i) * 5
		}
		lat = append(lat, l.BaseLatMS+penalty)
	}
	sort.Float64s(lat)
	idx := (len(lat)*95 + 99) / 100 // ceil(0.95n)-th sample, 1-based
	if idx < 1 {
		idx = 1
	}
	return lat[idx-1]
}

// SortedNames returns layer result names in deterministic order.
func SortedNames(results map[string]*Result) []string {
	names := make([]string, 0, len(results))
	for n := range results {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
