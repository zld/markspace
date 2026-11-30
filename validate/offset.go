// Package validate checks the temporal relationship of every timed event
// against its target track and preserves source offsets for anything that
// falls outside the usable timeline.
package validate

import (
	"sort"

	"streamcheck/timeline"
)

// Window is the valid common-clock span of one target track.
type Window struct {
	Track     string
	StartTick int64
	EndTick   int64 // exclusive
}

// TrackWindows derives one window per rendition from its first/last fragment.
func TrackWindows(renditions map[string]*timeline.Rendition) []Window {
	ids := make([]string, 0, len(renditions))
	for id := range renditions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Window, 0, len(ids))
	for _, id := range ids {
		frags := videoSegments(renditions[id])
		if len(frags) == 0 {
			continue
		}
		out = append(out, Window{
			Track:     id,
			StartTick: frags[0].CommonStart.Value,
			EndTick:   frags[len(frags)-1].CommonEnd.Value,
		})
	}
	return out
}

// Events marks out-of-bounds events on every rendition. An event is in bounds
// only when its start (and end, when present) lies inside the rendition span.
// Rejected events keep their source offset in the error bag and are flagged so
// the manifest builder never admits them; recovery never erases the record.
func Events(renditions map[string]*timeline.Rendition, bag *timeline.ErrorBag) int {
	rejected := 0
	for id, r := range renditions {
		win := windowFor(TrackWindows(renditions), id)
		for i := range r.Events {
			ev := &r.Events[i]
			if !inside(win, ev) {
				ev.InBounds = false
				rejected++
				bag.Add(timeline.NewError(id, timeline.StageValidate, "event-bounds", ev.RawOffset, true,
					"%s event %s at common tick %d outside track window [%d,%d)",
					ev.Kind, ev.ID, ev.CommonTime.Value, win.StartTick, win.EndTick))
			}
		}
		for _, f := range r.Segments {
			for i := range f.Events {
				ev := &f.Events[i]
				if !inside(win, ev) {
					ev.InBounds = false
					rejected++
					bag.Add(timeline.NewError(id, timeline.StageValidate, "event-bounds", ev.RawOffset, true,
						"%s event %s at common tick %d outside track window [%d,%d)",
						ev.Kind, ev.ID, ev.CommonTime.Value, win.StartTick, win.EndTick))
				}
			}
		}
	}
	return rejected
}

func windowFor(wins []Window, track string) Window {
	for _, w := range wins {
		if w.Track == track {
			return w
		}
	}
	return Window{Track: track}
}

func inside(w Window, ev *timeline.TimedEvent) bool {
	if ev.CommonTime.Value < w.StartTick || ev.CommonTime.Value >= w.EndTick {
		return false
	}
	if ev.CommonEnd.Value != 0 && ev.CommonEnd.Value > w.EndTick {
		return false
	}
	return true
}

// videoSegments returns only the video fragments of a rendition, which are the
// fragments that define shared cut points.
func videoSegments(r *timeline.Rendition) []*timeline.MediaFragment {
	var out []*timeline.MediaFragment
	for _, f := range r.Segments {
		if f.Kind == timeline.KindVideo {
			out = append(out, f)
		}
	}
	return out
}

// Boundaries confirms every rendition's fragment starts/ends differ by no more
// than one common-clock tick, returning the maximum observed error.
func Boundaries(renditions map[string]*timeline.Rendition) (int64, []*timeline.MediaError) {
	var errs []*timeline.MediaError
	ids := make([]string, 0, len(renditions))
	for id := range renditions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	maxErr := int64(0)
	n := minSegCount(renditions, ids)
	for i := 0; i < n; i++ {
		var slo, shi, elo, ehi int64
		slo, elo = 1<<62, 1<<62
		shi, ehi = -1<<62, -1<<62
		for _, id := range ids {
			seg := videoSegments(renditions[id])[i]
			s := seg.CommonStart.Value
			e := seg.CommonEnd.Value
			slo = min64(slo, s)
			shi = max64(shi, s)
			elo = min64(elo, e)
			ehi = max64(ehi, e)
		}
		if d := shi - slo; d > maxErr {
			maxErr = d
		}
		if d := ehi - elo; d > maxErr {
			maxErr = d
		}
		if shi-slo > 1 || ehi-elo > 1 {
			errs = append(errs, timeline.NewError("", timeline.StageValidate, "boundary", -1, false,
				"segment %d boundary spread start=%d end=%d ticks exceeds 1", i, shi-slo, ehi-elo))
		}
	}
	return maxErr, errs
}

func minSegCount(m map[string]*timeline.Rendition, ids []string) int {
	n := int(^uint(0) >> 1)
	for _, id := range ids {
		if c := len(videoSegments(m[id])); c < n {
			n = c
		}
	}
	if n == int(^uint(0)>>1) {
		return 0
	}
	return n
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
