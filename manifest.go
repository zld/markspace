package archive

import (
	"encoding/json"
	"fmt"
	"sort"
)

// Summary is the quantitative digest printed by the demo. All byte counts are
// exact; "estimated" is what the budget planner admitted, "spent" is what was
// actually copied.
type Summary struct {
	MediaBytes       int64 `json:"media_bytes"`
	RTPBytes         int64 `json:"rtp_bytes"`
	InputBytes       int64 `json:"input_bytes"`
	PacketsReceived  int   `json:"packets_received"`
	PacketsOrdered   int   `json:"packets_ordered"`
	DuplicatePackets int   `json:"duplicate_packets"`
	ReorderedPackets int   `json:"reordered_packets"`
	MissingPackets   int   `json:"missing_packets"`
	MissingBursts    int   `json:"missing_bursts"`
	AnomalyIntervals int   `json:"anomaly_intervals"`
	AnomalyCount     int   `json:"anomaly_count"`
	RestoredItems    int   `json:"restored_items"`
	SkippedItems     int   `json:"skipped_items"`
	FailedItems      int   `json:"failed_items"`
	// DeferredItems counts blocks postponed by the budget; DeferredIntervals
	// counts the distinct interval runs those postponements cover.
	DeferredItems     int `json:"deferred_items"`
	DeferredIntervals int `json:"deferred_intervals"`
	// BudgetEstimated is the total cost of every validated interval and
	// BudgetSpent is what admission allowed; the deviation is the shortfall.
	BudgetEstimated int64  `json:"budget_estimated_bytes"`
	BudgetSpent     int64  `json:"budget_spent_bytes"`
	BudgetDeviation int64  `json:"budget_deviation_bytes"`
	RestoredSHA256  string `json:"restored_sha256"`
	ManifestSHA256  string `json:"manifest_sha256,omitempty"`
	InputDigest     string `json:"input_digest"`
	JobKey          string `json:"job_key"`
}

// Manifest is the deterministic artifact. Every slice is canonicalized before
// marshaling, so the same inputs and params produce byte-identical output.
type Manifest struct {
	Schema    int            `json:"schema"`
	Job       string         `json:"job"`
	Seed      int64          `json:"seed"`
	Params    Params         `json:"params"`
	Summary   Summary        `json:"summary"`
	Entries   []Entry        `json:"entries"`
	Anomalies []AnomalyError `json:"anomalies"`
	Note      string         `json:"note,omitempty"`
}

// Canonicalize applies every ordering and de-duplication rule the manifest
// contract promises. It is idempotent.
func (m *Manifest) Canonicalize() {
	if m.Entries == nil {
		m.Entries = []Entry{}
	}
	if m.Anomalies == nil {
		m.Anomalies = []AnomalyError{}
	}
	canonicalizeEntries(m.Entries)
	SortAnomalies(m.Anomalies)
	m.Summary.AnomalyCount = len(m.Anomalies)
	m.Summary.AnomalyIntervals = len(m.Entries)
	if m.Params.Seed != 0 && m.Seed == 0 {
		m.Seed = m.Params.Seed
	}
	m.Params = m.Params.Normalized()
}

// ManifestBytes renders the canonical byte form.
func ManifestBytes(m *Manifest) ([]byte, error) {
	if m == nil {
		return nil, fmt.Errorf("nil manifest")
	}
	m.Canonicalize()
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ManifestDigest is the SHA-256 printed by the demo.
func ManifestDigest(b []byte) string { return HashHex(sha256Bytes(b)) }

func canonicalizeEntries(entries []Entry) {
	for i := range entries {
		e := &entries[i]
		if e.Tracks == nil {
			e.Tracks = []uint64{}
		}
		if e.Sources == nil {
			e.Sources = []string{}
		}
		if e.Parts == nil {
			e.Parts = []string{}
		}
		if e.Codes == nil {
			e.Codes = []ErrorCode{}
		}
		if e.Stages == nil {
			e.Stages = []Stage{}
		}
		if e.Offsets == nil {
			e.Offsets = []int64{}
		}
		e.Tracks = uniqueUints(e.Tracks)
		sort.Strings(e.Sources)
		e.Sources = uniqStrings(e.Sources)
		sort.Strings(e.Parts)
		e.Parts = uniqStrings(e.Parts)
		sort.Slice(e.Codes, func(a, b int) bool { return e.Codes[a] < e.Codes[b] })
		e.Codes = uniqCodes(e.Codes)
		sort.Slice(e.Stages, func(a, b int) bool { return e.Stages[a] < e.Stages[b] })
		e.Stages = uniqStages(e.Stages)
		sort.Slice(e.Offsets, func(a, b int) bool { return e.Offsets[a] < e.Offsets[b] })
		e.Offsets = uniqueInt64(e.Offsets)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i].Interval, entries[j].Interval
		if a.Start != b.Start {
			return a.Start < b.Start
		}
		if a.End != b.End {
			return a.End < b.End
		}
		if entries[i].Conclusion != entries[j].Conclusion {
			return entries[i].Conclusion < entries[j].Conclusion
		}
		return entries[i].Detail < entries[j].Detail
	})
}

func uniqueUints(in []uint64) []uint64 {
	if len(in) == 0 {
		return []uint64{}
	}
	sort.Slice(in, func(i, j int) bool { return in[i] < in[j] })
	out := in[:1]
	for _, v := range in[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}

func uniqueInt64(in []int64) []int64 {
	if len(in) == 0 {
		return []int64{}
	}
	out := in[:1]
	for _, v := range in[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}

func uniqStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := in[:1]
	for _, v := range in[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}

func uniqCodes(in []ErrorCode) []ErrorCode {
	if len(in) == 0 {
		return []ErrorCode{}
	}
	out := in[:1]
	for _, v := range in[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}

func uniqStages(in []Stage) []Stage {
	if len(in) == 0 {
		return []Stage{}
	}
	out := in[:1]
	for _, v := range in[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}
