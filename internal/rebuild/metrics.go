package rebuild

import (
	"sort"

	"mediatrace/internal/ingest"
)

// Metrics is the quantified result set asserted by the acceptance criteria.
type Metrics struct {
	ItemCount    int     `json:"item_count"`
	Missing      int     `json:"missing"`       // RTP sequence gaps
	Duplicates   int     `json:"duplicates"`    // repeated event seqs + RTP seqs
	MaxLateNanos int64   `json:"max_late_nanos"`
	LateNanos    []int64 `json:"late_nanos"`    // per item, 0 when no event
	InputBytes   int64   `json:"input_bytes"`
	OutputBytes  int64   `json:"output_bytes"`  // filled by the worker stage
	ByteDelta    int64   `json:"byte_delta"`    // output - input
}

// CountMetrics scans the raw parsed streams and the rebuilt state. Counting
// happens before any delivery decision so infeasible runs still get numbers.
func CountMetrics(in Input, st *State) Metrics {
	m := Metrics{ItemCount: len(st.Points)}

	m.Missing, m.Duplicates = countRTP(in.RTP)
	m.Duplicates += countEventDupes(in.Events)

	for _, pt := range st.Points {
		m.LateNanos = append(m.LateNanos, pt.LateNanos)
		if pt.LateNanos > m.MaxLateNanos {
			m.MaxLateNanos = pt.LateNanos
		}
		m.InputBytes += pt.InputBytes
	}
	return m
}

// countRTP returns (missing, duplicates) over the RTP sequence space. Missing
// counts every absent sequence between the observed min and max; duplicates
// count extra arrivals of a sequence beyond its first.
func countRTP(res *ingest.RTPResult) (missing, dupes int) {
	if res == nil || len(res.Records) == 0 {
		return 0, 0
	}
	counts := map[uint16]int{}
	minSeq, maxSeq := res.Records[0].Seq, res.Records[0].Seq
	for _, rec := range res.Records {
		counts[rec.Seq]++
		if rec.Seq < minSeq {
			minSeq = rec.Seq
		}
		if rec.Seq > maxSeq {
			maxSeq = rec.Seq
		}
	}
	for _, n := range counts {
		if n > 1 {
			dupes += n - 1
		}
	}
	// Walk the range without overflowing at the uint16 boundary.
	for seq := minSeq; ; seq++ {
		if counts[seq] == 0 {
			missing++
		}
		if seq == maxSeq {
			break
		}
	}
	return missing, dupes
}

// countEventDupes counts repeated event sequence numbers.
func countEventDupes(res *ingest.EventResult) int {
	if res == nil {
		return 0
	}
	counts := map[uint32]int{}
	for _, rec := range res.Records {
		counts[rec.Seq]++
	}
	dupes := 0
	for _, n := range counts {
		if n > 1 {
			dupes += n - 1
		}
	}
	return dupes
}

// OutOfOrderCount reports how many RTP records arrived after a later sequence
// had already been seen. It is informational for the trace report.
func OutOfOrderCount(res *ingest.RTPResult) int {
	if res == nil {
		return 0
	}
	max := uint16(0)
	started := false
	out := 0
	// Sort a copy by arrival index (records are already in arrival order).
	for _, rec := range res.Records {
		if started && compareSeq(rec.Seq, max) < 0 {
			out++
		}
		if !started || compareSeq(rec.Seq, max) > 0 {
			max = rec.Seq
			started = true
		}
	}
	return out
}

// compareSeq orders two uint16 sequence numbers assuming the gap between them
// is smaller than half the space (standard RTP serial arithmetic).
func compareSeq(a, b uint16) int {
	d := int16(a - b)
	switch {
	case d < 0:
		return -1
	case d > 0:
		return 1
	default:
		return 0
	}
}

// SortedDamage returns damage records ordered by stream then offset.
func SortedDamage(in Input) []TaggedDamage {
	st := &State{}
	st.collectDamage(in)
	out := st.Damage
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Stream == out[j].Stream {
			return out[i].Offset < out[j].Offset
		}
		return out[i].Stream < out[j].Stream
	})
	return out
}
