package archive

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
		e := index[k]
		e.Conclusion = concludeEntry(e)
		out = append(out, *e)
	}
	canonicalizeEntries(out)
	return out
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
