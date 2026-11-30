// Package manifest turns aligned boundaries into deterministic segment plans
// and writes machine-comparable manifests.
package manifest

import (
	"sort"

	"streamcheck/timeline"
	"streamcheck/transform"
)

// FileRef points at one fragment artifact inside a rendition directory.
type FileRef struct {
	Path       string
	ByteSize   int
	FrameCount int
	Keyframe   bool
	StartTicks int64
	EndTicks   int64
}

// EventRef is an in-bounds timed event admitted to a segment.
type EventRef struct {
	Kind    string
	ID      string
	Offset  int64
	AtTick  int64
	EndTick int64
}

// Segment is one shared cut across every rendition.
type Segment struct {
	Index      int
	StartTicks int64
	EndTicks   int64
	Files      map[string]FileRef
	Events     []EventRef
}

// Manifest is the complete deterministic output of the pipeline.
type Manifest struct {
	CommonClockHz  uint64
	SegmentCount   int
	RenditionIDs   []string
	Segments       []Segment
	Stats          timeline.Stats
	AlignmentError int64
}

// PlanConfig names fragment files using the fixture convention.
type PlanConfig struct {
	// FileName maps (rendition id, segment index) to a relative file path.
	FileName func(rendition string, segIdx int) string
}

// DefaultPlanConfig uses "<rendition>/video-<n>.m4s".
func DefaultPlanConfig() PlanConfig {
	return PlanConfig{FileName: func(rendition string, segIdx int) string {
		return rendition + "/video-" + string(rune('0'+segIdx)) + ".m4s"
	}}
}

// Build assembles segments from aligned boundaries. Only keyframe fragments
// are admitted, and only events inside a segment's [start,end) window.
func Build(renditions map[string]*timeline.Rendition, rep transform.AlignmentReport,
	cfg PlanConfig, stats timeline.Stats) (*Manifest, error) {
	if rep.Rejected {
		return nil, errAlign(rep.RejectReason)
	}
	ids := make([]string, 0, len(renditions))
	for id := range renditions {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	m := &Manifest{
		CommonClockHz:  timeline.CommonClockTicksPerSecond,
		RenditionIDs:   ids,
		AlignmentError: rep.MaxErrorTicks,
		Stats:          stats,
	}
	for bi, b := range rep.Boundaries {
		seg := Segment{Index: bi, StartTicks: b.CommonStart, EndTicks: b.CommonEnd, Files: map[string]FileRef{}}
		for _, id := range ids {
			r := renditions[id]
			var frag *timeline.MediaFragment
			for _, f := range r.Segments {
				if f.Kind != timeline.KindVideo {
					continue
				}
				if f.CommonStart.Value == b.CommonStart ||
					(len(rep.PerRendition[id]) > bi && f.CommonStart.Value == rep.PerRendition[id][bi].CommonStart) {
					frag = f
					break
				}
			}
			if frag == nil {
				return nil, errAlign("no fragment matched boundary " + itoa(int64(bi)) + " for " + id)
			}
			if len(frag.Samples) == 0 || !frag.Samples[0].Keyframe {
				return nil, errAlign("boundary " + itoa(int64(bi)) + " fragment of " + id + " does not start on a keyframe")
			}
			seg.Files[id] = FileRef{
				Path:       cfg.FileName(id, bi),
				ByteSize:   fragmentSize(r, frag),
				FrameCount: len(frag.Samples),
				Keyframe:   true,
				StartTicks: frag.CommonStart.Value,
				EndTicks:   frag.CommonEnd.Value,
			}
			seg.Events = appendEvents(seg.Events, frag.Events, b)
		}
		// Sidecar events owned by each rendition, filtered to the window.
		for _, id := range ids {
			seg.Events = appendEvents(seg.Events, renditions[id].Events, b)
		}
		seg.Events = dedupeEvents(seg.Events)
		sort.Slice(seg.Events, func(i, j int) bool {
			if seg.Events[i].AtTick != seg.Events[j].AtTick {
				return seg.Events[i].AtTick < seg.Events[j].AtTick
			}
			return seg.Events[i].Kind < seg.Events[j].Kind
		})
		m.Segments = append(m.Segments, seg)
	}
	m.SegmentCount = len(m.Segments)
	return m, nil
}

func fragmentSize(r *timeline.Rendition, f *timeline.MediaFragment) int {
	n := 0
	for _, s := range f.Samples {
		n += len(s.Payload)
	}
	return n
}

func appendEvents(out []EventRef, events []timeline.TimedEvent, b transform.Boundary) []EventRef {
	for _, ev := range events {
		if !ev.InBounds {
			continue
		}
		t := ev.CommonTime.Value
		if t >= b.CommonStart && t < b.CommonEnd {
			out = append(out, EventRef{
				Kind: ev.Kind, ID: ev.ID, Offset: ev.RawOffset,
				AtTick: t, EndTick: ev.CommonEnd.Value,
			})
		}
	}
	return out
}

func dedupeEvents(in []EventRef) []EventRef {
	seen := map[EventRef]bool{}
	out := in[:0]
	for _, e := range in {
		if seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	return out
}

type alignError struct{ msg string }

func (e *alignError) Error() string { return "manifest: " + e.msg }
func errAlign(msg string) error     { return &alignError{msg: msg} }

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
