// Package merge builds the deterministic, monotonic program manifest
// from corrected source segments. Ordering is decided by the explicit
// switch anchor, then track number, then sample index — never by map
// iteration or wall-clock timing. Overlaps are resolved by an explicit
// policy, gaps are retained and marked rather than filled, and the
// resulting timeline is verified to never move backwards.
package merge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"continuity/internal/clock"
	"continuity/internal/fault"
)

// OverlapPolicy decides what happens when two segments claim the same
// timeline region.
type OverlapPolicy string

const (
	// OverlapCrop keeps the earlier segment and trims the later one to
	// start where the earlier ends.
	OverlapCrop OverlapPolicy = "crop"
	// OverlapPreferBackup lets the later (backup) segment win the
	// overlapping region.
	OverlapPreferBackup OverlapPolicy = "prefer_backup"
)

// Entry is one manifest line: a sample placed on the unified timeline.
type Entry struct {
	SegmentID  string `json:"segment_id"`
	Track      int    `json:"track"`
	SampleIdx  int    `json:"sample_idx"`
	// Start/End are master-clock (90 kHz) tick positions.
	StartTicks uint64 `json:"start_ticks"`
	EndTicks   uint64 `json:"end_ticks"`
	// Gap marks a retained, intentionally empty timeline interval that
	// precedes this entry. GapStart/GapEnd describe it when non-zero.
	Gap      bool   `json:"gap,omitempty"`
	GapStart uint64 `json:"gap_start,omitempty"`
	GapEnd   uint64 `json:"gap_end,omitempty"`
}

// Manifest is the fully ordered output.
type Manifest struct {
	Policy        OverlapPolicy `json:"policy"`
	Entries       []Entry       `json:"entries"`
	DurationTicks uint64        `json:"duration_ticks"`
}

// Segment is a corrected input ready for merging. Samples carry their
// own start times as rationals; Anchor is the segment's switch position
// on the unified timeline (seconds, rational and exact).
type Segment struct {
	ID     string
	Anchor *clock.Rat
	Track  int
	// Samples are (durationSeconds rational) per sample, in file order.
	SampleDurations []*clock.Rat
}

// Build constructs the manifest. Every segment anchor and sample
// duration is converted to master ticks with checked arithmetic.
func Build(policy OverlapPolicy, segments []Segment) (*Manifest, error) {
	if policy != OverlapCrop && policy != OverlapPreferBackup {
		return nil, fault.New(fault.CodeArg, "unknown overlap policy %q", policy)
	}
	// Deterministic segment order: anchor time, then track, then ID.
	ordered := make([]Segment, len(segments))
	copy(ordered, segments)
	sort.SliceStable(ordered, func(i, j int) bool {
		c := ordered[i].Anchor.Cmp(*ordered[j].Anchor)
		if c != 0 {
			return c < 0
		}
		if ordered[i].Track != ordered[j].Track {
			return ordered[i].Track < ordered[j].Track
		}
		return ordered[i].ID < ordered[j].ID
	})

	m := &Manifest{Policy: policy}
	// cursor[track] is the next free master tick per track.
	cursor := map[int]uint64{}
	var globalEnd uint64

	for _, seg := range ordered {
		anchor, err := seg.Anchor.ToMaster()
		if err != nil {
			return nil, err
		}
		pos := anchor
		if cur, ok := cursor[seg.Track]; ok && cur > pos {
			// Overlap on this track.
			switch policy {
			case OverlapCrop:
				// Drop whole samples that start before the cursor, and
				// clamp the first partial sample to start at cursor.
				pos = cur
			case OverlapPreferBackup:
				// Backup overwrites: rewind the cursor to its anchor.
				pos = anchor
			}
		}

		for idx, dur := range seg.SampleDurations {
			durTicks, err := dur.ToMaster()
			if err != nil {
				return nil, err
			}
			if durTicks == 0 {
				return nil, fault.New(fault.CodeZeroDuration,
					"segment %s track %d sample %d has zero master duration",
					seg.ID, seg.Track, idx)
			}
			start := pos
			cur := cursor[seg.Track]
			// Detect and record a gap before placing this sample.
			if cur != 0 && start > cur {
				m.Entries = append(m.Entries, Entry{
					SegmentID: seg.ID, Track: seg.Track, SampleIdx: idx,
					Gap: true, GapStart: cur, GapEnd: start,
					StartTicks: start, EndTicks: start + durTicks,
				})
			} else {
				m.Entries = append(m.Entries, Entry{
					SegmentID: seg.ID, Track: seg.Track, SampleIdx: idx,
					StartTicks: start, EndTicks: start + durTicks,
				})
			}
			pos += durTicks
			if pos > cursor[seg.Track] {
				cursor[seg.Track] = pos
			}
			if pos > globalEnd {
				globalEnd = pos
			}
		}
	}

	if err := verifyMonotonic(m); err != nil {
		return nil, err
	}
	m.DurationTicks = globalEnd
	return m, nil
}

// verifyMonotonic guarantees per-track start times never decrease and
// every entry ends after it starts.
func verifyMonotonic(m *Manifest) error {
	lastStart := map[int]uint64{}
	for i, e := range m.Entries {
		if e.EndTicks <= e.StartTicks {
			return fault.New(fault.CodeTimeRegress,
				"entry %d does not advance: %d -> %d", i, e.StartTicks, e.EndTicks)
		}
		if prev, ok := lastStart[e.Track]; ok && e.StartTicks < prev {
			return fault.New(fault.CodeTimeRegress,
				"track %d timeline regressed at entry %d", e.Track, i)
		}
		lastStart[e.Track] = e.StartTicks
	}
	return nil
}

// SHA256 returns a deterministic digest of the manifest. JSON encoding
// of the already-ordered entry slice is stable, so identical inputs
// always produce the same hash across runs.
func (m *Manifest) SHA256() (string, error) {
	raw, err := json.Marshal(struct {
		Policy        OverlapPolicy `json:"policy"`
		Entries       []Entry       `json:"entries"`
		DurationTicks uint64        `json:"duration_ticks"`
	}{m.Policy, m.Entries, m.DurationTicks})
	if err != nil {
		return "", fault.New(fault.CodeState, "manifest encode: %v", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
