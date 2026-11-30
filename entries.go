package archive

import "sort"

// Entry is one traceable anomaly row: a time interval, every source that
// contributed, and a per-item verdict. Intervals are half-open [Start, End).
type Entry struct {
	Interval   Interval    `json:"interval"`
	Tracks     []uint64    `json:"tracks"`
	Sources    []string    `json:"sources"`
	Parts      []string    `json:"parts"`
	Codes      []ErrorCode `json:"codes"`
	Stages     []Stage     `json:"stages"`
	Offsets    []int64     `json:"offsets"`
	Conclusion Conclusion  `json:"conclusion"`
	Restored   int         `json:"restored_blocks"`
	Skipped    int         `json:"skipped_blocks"`
	Failed     int         `json:"failed_blocks"`
	Deferred   int         `json:"deferred_blocks"`
	Bytes      int64       `json:"bytes"`
	Detail     string      `json:"detail,omitempty"`
	Expected   string      `json:"expected,omitempty"`
	Actual     string      `json:"actual,omitempty"`
}

// Conclusion is the per-entry verdict.
type Conclusion string

const (
	ConclusionRestored Conclusion = "restored"
	ConclusionSkipped  Conclusion = "skipped"
	ConclusionFailed   Conclusion = "failed"
	ConclusionDeferred Conclusion = "deferred"
)

// BuildEntries merges media, RTP and budget anomalies into interval-keyed
// entries and folds per-block verdicts into them. Restored blocks only
// contribute to an entry when that interval is already anomalous, so a clean
// input yields an empty entry list.
func BuildEntries(mediaAnoms, rtpAnoms, budgetAnoms []AnomalyError, blocks []Block, status []BlockStatus, clusters []ClusterInfo) []Entry {
	type key struct{ start, end int64 }
	index := map[key]*Entry{}
	var order []key

	touch := func(iv Interval) *Entry {
		k := key{iv.Start, iv.End}
		if e, ok := index[k]; ok {
			return e
		}
		e := &Entry{Interval: iv}
		index[k] = e
		order = append(order, k)
		return e
	}
	add := func(a AnomalyError) {
		e := touch(a.Interval)
		e.Codes = append(e.Codes, a.Code)
		e.Stages = append(e.Stages, a.Stage)
		e.Offsets = append(e.Offsets, a.Offset)
		e.Sources = append(e.Sources, a.Source)
		e.Parts = append(e.Parts, a.Part)
		if a.Track != 0 {
			e.Tracks = append(e.Tracks, a.Track)
		}
		if e.Detail == "" && a.Message != "" {
			e.Detail = a.Message
		}
		if e.Expected == "" && a.Expected != "" {
			e.Expected = a.Expected
		}
		if e.Actual == "" && a.Actual != "" {
			e.Actual = a.Actual
		}
	}
	for _, a := range mediaAnoms {
		add(a)
	}
	for _, a := range rtpAnoms {
		add(a)
	}
	for _, a := range budgetAnoms {
		add(a)
	}

	clusterByIndex := map[int]ClusterInfo{}
	for _, c := range clusters {
		clusterByIndex[c.Index] = c
	}
	findEntry := func(iv Interval) *Entry {
		for _, k := range order {
			e := index[k]
			if Overlaps(e.Interval, iv) || (e.Interval.Start == iv.Start && e.Interval.End == iv.End) {
				return e
			}
		}
		return nil
	}
	for i, b := range blocks {
		if i >= len(status) {
			break
		}
		st := status[i]
		iv := Interval{Start: b.TimeNs, End: b.EndNs}
		if iv.Empty() {
			if cl, ok := clusterByIndex[b.Cluster]; ok {
				iv.End = cl.EndNs
				if iv.End <= iv.Start {
					iv.End = iv.Start
				}
			}
		}
		e := findEntry(iv)
		if st.Conclusion == ConclusionRestored {
			if e != nil {
				e.Restored++
				e.Bytes += int64(len(b.Frame))
				e.Parts = append(e.Parts, "media")
				e.Tracks = append(e.Tracks, b.Track)
			}
			continue
		}
		// Non-restored blocks always carry an interval so the manifest can
		// explain every omission, including those without a prior anomaly.
		if e == nil {
			iv = blockSpan(b, clusterByIndex[b.Cluster])
			e = touch(iv)
			e.Detail = st.Detail
			e.Codes = append(e.Codes, reasonCode(b.Reason))
			e.Stages = append(e.Stages, StageValidate)
		}
		e.Parts = append(e.Parts, "media")
		e.Tracks = append(e.Tracks, b.Track)
		switch st.Conclusion {
		case ConclusionFailed:
			e.Failed++
		case ConclusionDeferred:
			e.Deferred++
		default:
			e.Skipped++
		}
	}
	out := make([]Entry, 0, len(order))
	for _, k := range order {
		out = append(out, *index[k])
	}
	out = mergeOverlappingEntries(out)
	for i := range out {
		out[i].Conclusion = concludeEntry(&out[i])
	}
	canonicalizeEntries(out)
	return out
}

// mergeOverlappingEntries merges entries whose time intervals overlap. This is
// the cross-track merge rule: a damaged interval observed on two tracks, or a
// media anomaly and a transport burst covering the same span, becomes one row
// whose Sources and Tracks retain every origin. Exactly touching intervals
// stay separate so adjacent, distinct events are not blurred together. The
// merge is deterministic because input is already time-sorted.
func mergeOverlappingEntries(in []Entry) []Entry {
	if len(in) == 0 {
		return in
	}
	sort.SliceStable(in, func(i, j int) bool {
		if in[i].Interval.Start != in[j].Interval.Start {
			return in[i].Interval.Start < in[j].Interval.Start
		}
		return in[i].Interval.End < in[j].Interval.End
	})
	out := []Entry{in[0]}
	for _, e := range in[1:] {
		last := &out[len(out)-1]
		if Overlaps(last.Interval, e.Interval) {
			mergeEntryInto(last, e)
			continue
		}
		out = append(out, e)
	}
	return out
}

func mergeEntryInto(dst *Entry, src Entry) {
	if src.Interval.Start < dst.Interval.Start {
		dst.Interval.Start = src.Interval.Start
	}
	if src.Interval.End > dst.Interval.End {
		dst.Interval.End = src.Interval.End
	}
	dst.Tracks = append(dst.Tracks, src.Tracks...)
	dst.Sources = append(dst.Sources, src.Sources...)
	dst.Parts = append(dst.Parts, src.Parts...)
	dst.Codes = append(dst.Codes, src.Codes...)
	dst.Stages = append(dst.Stages, src.Stages...)
	dst.Offsets = append(dst.Offsets, src.Offsets...)
	dst.Restored += src.Restored
	dst.Skipped += src.Skipped
	dst.Failed += src.Failed
	dst.Deferred += src.Deferred
	dst.Bytes += src.Bytes
	if dst.Detail == "" {
		dst.Detail = src.Detail
	}
	if dst.Expected == "" {
		dst.Expected = src.Expected
	}
	if dst.Actual == "" {
		dst.Actual = src.Actual
	}
}

// concludeEntry applies a fixed precedence so a rerun yields the same verdict:
// a checksum or lost-packet failure dominates, then an explicit skip, then a
// budget deferral, then restoration.
func concludeEntry(e *Entry) Conclusion {
	if e.Failed > 0 || hasCode(e.Codes, CodeChecksumMismatch) || hasCode(e.Codes, CodeRTPMissingBurst) {
		return ConclusionFailed
	}
	if e.Skipped > 0 {
		return ConclusionSkipped
	}
	if e.Deferred > 0 || hasCode(e.Codes, CodeBudgetDeferred) {
		return ConclusionDeferred
	}
	if e.Restored > 0 {
		return ConclusionRestored
	}
	return ConclusionSkipped
}

// blockSpan returns the block's own span, falling back to the whole cluster so
// a point block still produces a non-degenerate interval.
func blockSpan(b Block, cl ClusterInfo) Interval {
	if b.EndNs > b.TimeNs {
		return Interval{Start: b.TimeNs, End: b.EndNs}
	}
	return Interval{Start: cl.StartNs, End: cl.EndNs}
}

// reasonCode maps a validation rejection to its stable code.
func reasonCode(reason string) ErrorCode {
	switch reason {
	case "checksum", "digest":
		return CodeChecksumMismatch
	case "truncated", "structural":
		return CodeTruncatedBlock
	}
	return CodeBadBlock
}

func hasCode(codes []ErrorCode, c ErrorCode) bool {
	for _, x := range codes {
		if x == c {
			return true
		}
	}
	return false
}
