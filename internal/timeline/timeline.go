// Package timeline owns the single time base shared by every mediasync
// subsystem. Timescales are rational (ticks per second), tick conversions are
// exact integer arithmetic, and the track graph records which tracks depend on
// which so the pipeline can order its stages deterministically.
package timeline

import (
	"errors"
	"fmt"
	"math/big"
	"sort"

	"mediasync/internal/fault"
)

// ErrOverflow is returned when an integer conversion would not fit in int64.
var ErrOverflow = errors.New("timeline: integer overflow")

// Rational is a positive ticks-per-second scale, always kept in lowest terms.
type Rational struct {
	Num int64 `json:"num"`
	Den int64 `json:"den"`
}

// NewRational normalises num/den. Both must be positive and fit the exact
// int64 range.
func NewRational(num, den int64) (Rational, error) {
	if num <= 0 || den <= 0 {
		return Rational{}, fmt.Errorf("timeline: rational must be positive, got %d/%d", num, den)
	}
	g := gcd64(num, den)
	return Rational{Num: num / g, Den: den / g}, nil
}

// MustRational is NewRational for constants and tests.
func MustRational(num, den int64) Rational {
	r, err := NewRational(num, den)
	if err != nil {
		panic(err)
	}
	return r
}

func gcd64(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// Cmp compares two rationals without floating point.
func (r Rational) Cmp(o Rational) int {
	l := new(big.Int).Mul(big.NewInt(r.Num), big.NewInt(o.Den))
	rr := new(big.Int).Mul(big.NewInt(o.Num), big.NewInt(r.Den))
	return l.Cmp(rr)
}

// Equal reports exact equality.
func (r Rational) Equal(o Rational) bool { return r.Num == o.Num && r.Den == o.Den }

// String renders the scale as "num/den" so journals stay deterministic.
func (r Rational) String() string { return fmt.Sprintf("%d/%d", r.Num, r.Den) }

// IsValid reports whether the scale can be used in conversions.
func (r Rational) IsValid() bool { return r.Num > 0 && r.Den > 0 }

// Seconds converts a tick count to seconds for display only. All decisions in
// mediasync use integer ticks.
func (r Rational) Seconds(ticks int64) float64 {
	return float64(ticks) * float64(r.Den) / float64(r.Num)
}

// ScaleTicks converts ticks expressed in r into ticks of dst using exact
// integer arithmetic. When the result is not integral the nearest tick is
// returned and exact is false; overflow is reported instead of wrapping.
func (r Rational) ScaleTicks(ticks int64, dst Rational) (out int64, exact bool, err error) {
	if !r.IsValid() || !dst.IsValid() {
		return 0, false, fmt.Errorf("timeline: invalid scale %s or %s", r, dst)
	}
	num := new(big.Int).Mul(big.NewInt(ticks), big.NewInt(r.Den))
	num.Mul(num, big.NewInt(dst.Num))
	den := new(big.Int).Mul(big.NewInt(dst.Den), big.NewInt(r.Num))
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	exact = rem.Sign() == 0
	if !exact {
		// Round half away from zero so the mapping is monotonic.
		twice := new(big.Int).Abs(rem)
		twice.Lsh(twice, 1)
		if twice.Cmp(new(big.Int).Abs(den)) >= 0 {
			if q.Sign() >= 0 {
				q.Add(q, big.NewInt(1))
			} else {
				q.Sub(q, big.NewInt(1))
			}
		}
	}
	if !q.IsInt64() {
		return 0, false, ErrOverflow
	}
	return q.Int64(), exact, nil
}

// TrackKind identifies what a track carries. Only raw bitstreams, keyframe
// indexes, subtitles, dialogue and generated PCM are in scope.
type TrackKind string

const (
	KindVideo    TrackKind = "video"
	KindAudio    TrackKind = "audio"
	KindSubtitle TrackKind = "subtitle"
	KindDialogue TrackKind = "dialogue"
	KindSFX      TrackKind = "sfx"
	KindIndex    TrackKind = "index"
)

// Track is one node of the track graph.
type Track struct {
	ID        uint32    `json:"id"`
	Kind      TrackKind `json:"kind"`
	Name      string    `json:"name"`
	Timescale Rational  `json:"timescale"`
	// StartTick is the first presentation tick on the media timeline, in this
	// track's own timescale.
	StartTick int64 `json:"start_tick"`
	// DurationTicks is the track length in its own timescale.
	DurationTicks int64 `json:"duration_ticks"`
	// Deps lists tracks that must be processed before this one.
	Deps []uint32 `json:"deps,omitempty"`
}

// EndTick returns the exclusive end of the track.
func (t Track) EndTick() int64 { return t.StartTick + t.DurationTicks }

// Graph is the explicit track graph with one master scale.
type Graph struct {
	Master Rational `json:"master"`
	tracks map[uint32]*Track
}

// NewGraph creates a graph with the given master scale.
func NewGraph(master Rational) (*Graph, error) {
	if !master.IsValid() {
		return nil, fmt.Errorf("timeline: invalid master scale %s", master)
	}
	return &Graph{Master: master, tracks: map[uint32]*Track{}}, nil
}

// Add inserts a track, rejecting duplicate IDs and unusable track data.
func (g *Graph) Add(t Track) error {
	if g.tracks == nil {
		g.tracks = map[uint32]*Track{}
	}
	if t.ID == 0 {
		return fmt.Errorf("timeline: track id must be non-zero")
	}
	if _, ok := g.tracks[t.ID]; ok {
		return fmt.Errorf("timeline: duplicate track id %d", t.ID)
	}
	if !t.Timescale.IsValid() {
		return fmt.Errorf("timeline: track %d has invalid timescale %s", t.ID, t.Timescale)
	}
	if t.DurationTicks < 0 {
		return fmt.Errorf("timeline: track %d has negative duration %d", t.ID, t.DurationTicks)
	}
	c := t
	c.Deps = append([]uint32(nil), t.Deps...)
	g.tracks[c.ID] = &c
	return nil
}

// Track returns a copy of the track with the given ID.
func (g *Graph) Track(id uint32) (Track, bool) {
	t, ok := g.tracks[id]
	if !ok {
		return Track{}, false
	}
	c := *t
	c.Deps = append([]uint32(nil), t.Deps...)
	return c, true
}

// Tracks returns tracks sorted by ID.
func (g *Graph) Tracks() []Track {
	out := make([]Track, 0, len(g.tracks))
	for _, t := range g.tracks {
		c := *t
		c.Deps = append([]uint32(nil), t.Deps...)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ToMaster converts a tick on track id into master ticks.
func (g *Graph) ToMaster(id uint32, tick int64) (int64, bool, error) {
	t, ok := g.tracks[id]
	if !ok {
		return 0, false, fmt.Errorf("timeline: unknown track %d", id)
	}
	return t.Timescale.ScaleTicks(tick, g.Master)
}

// FromMaster converts master ticks into ticks on track id.
func (g *Graph) FromMaster(id uint32, tick int64) (int64, bool, error) {
	t, ok := g.tracks[id]
	if !ok {
		return 0, false, fmt.Errorf("timeline: unknown track %d", id)
	}
	return g.Master.ScaleTicks(tick, t.Timescale)
}

// Interval is a half-open span on one track, in that track's own ticks.
type Interval struct {
	Track uint32 `json:"track"`
	Start int64  `json:"start"`
	End   int64  `json:"end"`
}

// Len returns the interval length in track ticks.
func (i Interval) Len() int64 { return i.End - i.Start }

// MasterRange maps an interval to master ticks, returning a locatable fault
// when the track is unknown, the interval is inverted, or conversion overflows.
func (g *Graph) MasterRange(i Interval) (fault.TickRange, *fault.Fault) {
	tr := fault.TickRange{Base: g.Master.String()}
	t, ok := g.tracks[i.Track]
	if !ok {
		return tr, &fault.Fault{Kind: fault.KindMissingAnchor, TrackID: i.Track, HasTrack: true,
			Detail: "interval references unknown track"}
	}
	if i.End < i.Start {
		tr.Start, tr.End = i.Start, i.End
		return tr, &fault.Fault{Kind: fault.KindNegativeDuration, TrackID: i.Track, HasTrack: true,
			Ticks: &tr, Detail: fmt.Sprintf("negative interval length %d", i.Len())}
	}
	start, _, err := t.Timescale.ScaleTicks(i.Start, g.Master)
	if err != nil {
		return tr, overflowFault(t, i.Start, err)
	}
	end, _, err := t.Timescale.ScaleTicks(i.End, g.Master)
	if err != nil {
		return tr, overflowFault(t, i.End, err)
	}
	tr.Start, tr.End = start, end
	return tr, nil
}

func overflowFault(t *Track, tick int64, err error) *fault.Fault {
	return &fault.Fault{Kind: fault.KindOverflow, TrackID: t.ID, HasTrack: true,
		Detail: fmt.Sprintf("tick %d on track %d: %v", tick, t.ID, err)}
}

// Validate reports structural problems and missing anchors as locatable
// faults. It does not stop at the first defect.
func (g *Graph) Validate() fault.Report {
	rep := fault.Report{Stage: "timeline"}
	for _, t := range g.Tracks() {
		tr := fault.TickRange{Start: t.StartTick, End: t.EndTick(), Base: t.Timescale.String()}
		if t.DurationTicks < 0 {
			rep.Add(fault.Fault{Kind: fault.KindNegativeDuration, TrackID: t.ID, HasTrack: true,
				Ticks: &tr, Detail: "negative track duration"})
		}
		if !t.Timescale.IsValid() {
			rep.Add(fault.Fault{Kind: fault.KindInvalidTimebase, TrackID: t.ID, HasTrack: true,
				Detail: "non-positive timescale"})
		}
		for _, dep := range t.Deps {
			if dep == t.ID {
				rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: t.ID, HasTrack: true,
					Ticks: &tr, Detail: "track depends on itself"})
				continue
			}
			if _, ok := g.tracks[dep]; !ok {
				rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: t.ID, HasTrack: true,
					Ticks: &tr, Detail: fmt.Sprintf("missing dependency track %d", dep)})
			}
		}
	}
	return rep
}

// TopoOrder returns a dependency-respecting order, breaking ties by track ID so
// reruns publish in an identical sequence. Cycles and missing dependencies are
// reported as faults and prevent an order from being returned.
func (g *Graph) TopoOrder() ([]uint32, fault.Report) {
	rep := g.Validate()
	if rep.HasErrors() {
		return nil, rep
	}
	ids := make([]uint32, 0, len(g.tracks))
	indeg := make(map[uint32]int, len(g.tracks))
	dependents := make(map[uint32][]uint32, len(g.tracks))
	for id, t := range g.tracks {
		ids = append(ids, id)
		indeg[id] = len(t.Deps)
		for _, dep := range t.Deps {
			dependents[dep] = append(dependents[dep], id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	ready := make([]uint32, 0, len(ids))
	for _, id := range ids {
		if indeg[id] == 0 {
			ready = append(ready, id)
		}
	}
	order := make([]uint32, 0, len(ids))
	for len(ready) > 0 {
		sort.Slice(ready, func(i, j int) bool { return ready[i] < ready[j] })
		id := ready[0]
		ready = ready[1:]
		order = append(order, id)
		next := append([]uint32(nil), dependents[id]...)
		sort.Slice(next, func(i, j int) bool { return next[i] < next[j] })
		for _, dep := range next {
			indeg[dep]--
			if indeg[dep] == 0 {
				ready = append(ready, dep)
			}
		}
	}
	if len(order) != len(ids) {
		for _, id := range ids {
			if indeg[id] > 0 {
				t := g.tracks[id]
				rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: id, HasTrack: true,
					Detail: fmt.Sprintf("dependency cycle involving %v", t.Deps)})
			}
		}
		return nil, rep
	}
	return order, rep
}

// Anchor is one expected point on the master timeline (for example a subtitle
// cue whose text must line up with dialogue). Anchor matching is exact on
// track ticks but reports the residual in master ticks.
type Anchor struct {
	Name    string `json:"name"`
	Track   uint32 `json:"track"`
	Tick    int64  `json:"tick"`
	Expects uint32 `json:"expects"`
	Want    int64  `json:"want"`
}

// Align checks anchors against their target tracks and returns the worst
// absolute error in master ticks. Missing anchors produce locatable faults.
func (g *Graph) Align(anchors []Anchor) (maxErr int64, rep fault.Report) {
	rep.Stage = "timeline"
	for _, a := range anchors {
		src, ok := g.tracks[a.Track]
		if !ok {
			rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: a.Track, HasTrack: true,
				Detail: "anchor " + a.Name + " references unknown track"})
			continue
		}
		_, ok = g.tracks[a.Expects]
		if !ok {
			rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: a.Track, HasTrack: true,
				Detail: "anchor " + a.Name + " expects unknown track"})
			continue
		}
		got, _, err := src.Timescale.ScaleTicks(a.Tick, g.Master)
		if err != nil {
			rep.Add(*overflowFault(src, a.Tick, err))
			continue
		}
		d := got - a.Want
		if d < 0 {
			d = -d
		}
		if d > maxErr {
			maxErr = d
		}
	}
	return maxErr, rep
}
