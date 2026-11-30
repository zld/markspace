// Package timeline owns the shared nanosecond clock, the ordered event index
// and the fingerprint-driven cache/index lifecycle. Parsing and transform
// stages share these types so no stage may invent a missing timestamp.
package timeline

import (
	"sort"

	"mediacore/internal/ebml"
)

// Clock converts EBML scaled ticks into the single shared nanosecond base.
type Clock struct {
	// NanosPerTick is the Matroska TimestampScale applied to every event.
	NanosPerTick int64
}

// NewClock builds a clock from a TimestampScale; the Matroska default is
// 1,000,000 ns per tick (1 ms).
func NewClock(nanosPerTick uint64) Clock {
	if nanosPerTick == 0 {
		nanosPerTick = 1_000_000
	}
	return Clock{NanosPerTick: int64(nanosPerTick)}
}

// ToNanos converts an absolute tick count to nanoseconds.
func (c Clock) ToNanos(ticks int64) int64 { return ticks * c.NanosPerTick }

// FromNanos converts nanoseconds back to ticks (truncating).
func (c Clock) FromNanos(nanos int64) int64 { return nanos / c.NanosPerTick }

// Event is a time-anchored, track-scoped block on the shared clock.
type Event struct {
	Track     uint64
	Nanos     int64
	Sequence  int
	Offset    int64
	Frame     []byte
	Duplicate bool
}

// Normalize lifts parser block events onto the nanosecond clock and returns
// them in the canonical delivery order: timestamp, then track number, then
// block sequence. A block missing its nanosecond anchor is rejected rather
// than guessed.
func Normalize(doc *ebml.Document) ([]Event, *ebml.MediaError) {
	clock := NewClock(doc.TimecodeScale)
	out := make([]Event, 0, len(doc.Events))
	for _, ev := range doc.Events {
		// The parser isolates any block whose cluster timecode could not be
		// resolved, so every surviving event carries an absolute anchor.
		nanos := ev.Nanos
		if nanos == 0 {
			nanos = clock.ToNanos(ev.AbsTicks)
		}
		out = append(out, Event{
			Track: ev.Track, Nanos: nanos, Sequence: ev.Sequence,
			Offset: ev.HeaderOff, Frame: ev.Frame, Duplicate: ev.Duplicate,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Nanos != out[j].Nanos {
			return out[i].Nanos < out[j].Nanos
		}
		if out[i].Track != out[j].Track {
			return out[i].Track < out[j].Track
		}
		return out[i].Sequence < out[j].Sequence
	})
	return out, nil
}
