package timeline

// EventLog is an append-only, deterministic record of every event fed into the
// pipeline. Replay re-processes the same bytes in the same order, so a late
// event triggers re-computation from the nearest checkpoint without changing
// the results of unaffected segments.
type EventLog struct {
	entries []logEntry
}

type logEntry struct {
	SegmentIndex int
	SampleIndex  int64
	Unified      Unit
	Payload      []byte // raw RTP packet bytes
}

// NewEventLog creates an empty event log.
func NewEventLog() *EventLog { return &EventLog{} }

// Append records one raw event at its unified timeline position.
func (l *EventLog) Append(seg int, sample int64, unified Unit, payload []byte) {
	cp := make([]byte, len(payload))
	copy(cp, payload)
	l.entries = append(l.entries, logEntry{
		SegmentIndex: seg,
		SampleIndex:  sample,
		Unified:      unified,
		Payload:      cp,
	})
}

// Len returns the number of logged events.
func (l *EventLog) Len() int { return len(l.entries) }

// Entry is an indexed view into the log.
type Entry struct {
	SegmentIndex int
	SampleIndex  int64
	Unified      Unit
	Payload      []byte
}

// At returns the entry at index i.
func (l *EventLog) At(i int) Entry {
	e := l.entries[i]
	return Entry{
		SegmentIndex: e.SegmentIndex,
		SampleIndex:  e.SampleIndex,
		Unified:      e.Unified,
		Payload:      e.Payload,
	}
}

// ReplayPlan describes a deterministic re-computation starting at a checkpoint.
type ReplayPlan struct {
	// FromEvent is the log index the replay restarts from.
	FromEvent int
	// SegmentIndex is the first segment whose outputs must be rebuilt.
	SegmentIndex int
	// Unified is the restart position on the unified timeline.
	Unified Unit
	// LateSample identifies the late event that triggered the replay.
	LateSample int64
}

// Checkpoint marks a committed segment boundary in the event log.
type Checkpoint struct {
	SegmentIndex int
	EventIndex   int
	Unified      Unit
}

// PlanReplay chooses the nearest checkpoint at or before the late event.
// Checkpoints are taken at segment boundaries and must be ordered by time.
// lateSegment is the segment owning the late event: the chosen checkpoint is
// the last completed segment strictly before it (falling back to the time
// comparison when no segment index is available).
func (l *EventLog) PlanReplay(lateSample int64, lateUnified Unit, lateSegment int, checkpoints []Checkpoint) ReplayPlan {
	plan := ReplayPlan{FromEvent: 0, SegmentIndex: 0, Unified: 0, LateSample: lateSample}
	for _, cp := range checkpoints {
		if lateSegment >= 0 {
			// Segment-ordered mode: take the last finalized segment strictly
			// before the late segment. Timing is ignored here because VFR
			// segment durations can make a prior segment's end time exceed a
			// late packet's own timestamp.
			if cp.SegmentIndex >= lateSegment {
				break
			}
			plan.FromEvent = cp.EventIndex
			plan.SegmentIndex = cp.SegmentIndex
			plan.Unified = cp.Unified
			continue
		}
		// Fallback for callers without a segment hint: pure time ordering.
		if cp.Unified <= lateUnified {
			plan.FromEvent = cp.EventIndex
			plan.SegmentIndex = cp.SegmentIndex
			plan.Unified = cp.Unified
		} else {
			break
		}
	}
	return plan
}

// Slice returns log entries starting at index from.
func (l *EventLog) Slice(from int) []Entry {
	if from > len(l.entries) {
		from = len(l.entries)
	}
	out := make([]Entry, 0, len(l.entries)-from)
	for i := from; i < len(l.entries); i++ {
		out = append(out, l.At(i))
	}
	return out
}
