package timeline

import (
	"sort"

	"mediasync/model"
)

// Watermark admits events only once their ordering window has been satisfied.
// Events arriving out of order are buffered; an event whose unified time is
// older than the high-water mark minus the configured window is rejected as
// late and must be replayed from the nearest checkpoint.
type Watermark struct {
	windowNS int64
	mark     Unit // high-water mark of every event ever admitted
	ready    []*PacketEvent
}

// NewWatermark creates a Watermark with the given reorder window (ns).
func NewWatermark(windowNS int64) *Watermark {
	return &Watermark{windowNS: windowNS}
}

// Mark returns the current high-water mark.
func (w *Watermark) Mark() Unit { return w.mark }

// Observe registers an event. It returns LATE_EVENT when the event falls
// behind the reorder window; otherwise it is buffered for Drain.
func (w *Watermark) Observe(ev *PacketEvent) error {
	threshold := int64(w.mark) - w.windowNS
	if int64(ev.Unified) < threshold {
		return model.NewError(model.CatLateEvent, "",
			"event arrived after the reorder window closed").
			AtSample(ev.SampleIndex)
	}
	if ev.Unified > w.mark {
		w.mark = ev.Unified
	}
	w.ready = append(w.ready, ev)
	return nil
}

// Drain returns buffered events that can no longer be overtaken by a
// re-ordered packet (their position is inside the reorder window behind the
// high-water mark), in unified time order, and removes them from the buffer.
func (w *Watermark) Drain() []*PacketEvent {
	limit := int64(w.mark) - w.windowNS
	out := make([]*PacketEvent, 0, len(w.ready))
	keep := make([]*PacketEvent, 0, len(w.ready))
	for _, ev := range w.ready {
		if int64(ev.Unified) <= limit {
			out = append(out, ev)
		} else {
			keep = append(keep, ev)
		}
	}
	w.ready = keep
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Unified != out[j].Unified {
			return out[i].Unified < out[j].Unified
		}
		return out[i].Sequence < out[j].Sequence
	})
	return out
}

// Flush returns all remaining buffered events in order and empties the buffer.
func (w *Watermark) Flush() []*PacketEvent {
	out := w.ready
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Unified != out[j].Unified {
			return out[i].Unified < out[j].Unified
		}
		return out[i].Sequence < out[j].Sequence
	})
	w.ready = nil
	return out
}

// Pending reports how many events are still inside the reorder window.
func (w *Watermark) Pending() int { return len(w.ready) }
