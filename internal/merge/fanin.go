// Package merge fans independently recovered renditions back in on the shared
// clock. Every layer is checked against the same start, end and cutpoint
// timestamps; a drift beyond the 1ms tolerance fails the merge but keeps the
// offending layer name and input positions so the cause stays locatable.
package merge

import (
	"fmt"

	"github.com/pion/rtp"

	"mediapipeline/internal/clock"
	"mediapipeline/internal/model"
)

// ToleranceNS is the maximum acceptable boundary deviation: one millisecond.
const ToleranceNS = clock.NS(1_000_000)

// LayerView is one recovered rendition projected onto the shared nanosecond
// clock. Positions are the packet index ranges used as input anchors.
type LayerView struct {
	Name      string
	ClockRate uint32
	Packets   []*rtp.Packet
	// StartNS/EndNS are this layer's own first/last presentation times
	// mapped onto the shared clock.
	StartNS clock.NS
	EndNS   clock.NS
}

// BoundaryError pairs a failure with the layer and retained input positions.
type BoundaryError struct {
	Err       *model.MediaError
	Layer     string
	Positions []int
}

// Alignment is the fan-in verdict across all layers.
type Alignment struct {
	OK              bool
	MaxDriftNS      clock.NS `json:"max_drift_ns"`
	MaxDriftMS      float64  `json:"rendition_boundary_ms"`
	ReferenceStart  clock.NS `json:"reference_start_ns"`
	ReferenceEnd    clock.NS `json:"reference_end_ns"`
	BoundaryErrors  []BoundaryError
	CutpointDriftNS []clock.NS
}

// FanIn aligns layers against the shared clock and its cutpoints. The first
// layer defines the reference boundaries; every other layer must match within
// ToleranceNS. Cutpoint drift is measured at each shared cutpoint using the
// nearest packet timestamp on every layer.
func FanIn(shared *clock.Clock, views []LayerView) *Alignment {
	a := &Alignment{OK: true}
	if len(views) == 0 {
		a.OK = false
		a.BoundaryErrors = []BoundaryError{{Err: model.NewError(
			model.CodeBoundaryDrift, "", -1, "no layers to align")}}
		return a
	}
	ref := views[0]
	a.ReferenceStart, a.ReferenceEnd = ref.StartNS, ref.EndNS

	for _, v := range views[1:] {
		if d := clock.Abs(v.StartNS - ref.StartNS); d > a.MaxDriftNS {
			a.MaxDriftNS = d
		}
		if d := clock.Abs(v.EndNS - ref.EndNS); d > a.MaxDriftNS {
			a.MaxDriftNS = d
		}
		if clock.Abs(v.StartNS-ref.StartNS) > ToleranceNS {
			a.OK = false
			a.BoundaryErrors = append(a.BoundaryErrors, BoundaryError{
				Layer: v.Name, Positions: []int{0},
				Err: model.NewError(model.CodeBoundaryDrift, v.Name, 0,
					"start drift %dms exceeds 1ms (layer=%v ref=%v)",
					(v.StartNS-ref.StartNS)/1_000_000, v.StartNS, ref.StartNS),
			})
		}
		endPos := len(v.Packets) - 1
		if clock.Abs(v.EndNS-ref.EndNS) > ToleranceNS {
			a.OK = false
			a.BoundaryErrors = append(a.BoundaryErrors, BoundaryError{
				Layer: v.Name, Positions: []int{endPos},
				Err: model.NewError(model.CodeBoundaryDrift, v.Name, int64(endPos),
					"end drift %dms exceeds 1ms (layer=%v ref=%v)",
					(v.EndNS-ref.EndNS)/1_000_000, v.EndNS, ref.EndNS),
			})
		}
	}

	// Per-cutpoint drift across layers.
	for _, cp := range shared.Cutpoints {
		var worst clock.NS
		var anchors []clock.NS
		for _, v := range views {
			if at, ok := nearestTimestampNS(v, cp.At); ok {
				anchors = append(anchors, at)
			}
		}
		for i := 1; i < len(anchors); i++ {
			if d := clock.Abs(anchors[i] - anchors[0]); d > worst {
				worst = d
			}
		}
		a.CutpointDriftNS = append(a.CutpointDriftNS, worst)
		if worst > ToleranceNS {
			a.OK = false
			a.BoundaryErrors = append(a.BoundaryErrors, BoundaryError{
				Layer:     "cutpoint:" + fmt.Sprint(cp.Index),
				Positions: []int{cp.Index},
				Err: model.NewError(model.CodeBoundaryDrift,
					fmt.Sprintf("cutpoint-%d", cp.Index), int64(cp.Index),
					"cutpoint drift %dms exceeds 1ms", worst/1_000_000),
			})
			if worst > a.MaxDriftNS {
				a.MaxDriftNS = worst
			}
		}
	}
	a.MaxDriftMS = float64(a.MaxDriftNS) / 1e6
	return a
}

// nearestTimestampNS finds the packet presentation time closest to target on
// the shared clock, returning false when the layer has no packets.
func nearestTimestampNS(v LayerView, target clock.NS) (clock.NS, bool) {
	if len(v.Packets) == 0 || v.ClockRate == 0 {
		return 0, false
	}
	var best clock.NS
	var bestDist clock.NS = 1 << 62
	for _, p := range v.Packets {
		at := clock.RTPToNS(uint64(p.Timestamp), v.ClockRate)
		d := clock.Abs(at - target)
		if d < bestDist {
			bestDist, best = d, at
		}
	}
	return best, true
}
