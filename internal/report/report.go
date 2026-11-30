// Package report renders the trace output: per-item mapping lines, aggregate
// metrics, damage with offsets, and a stable SHA-256 summary. Serialization is
// canonical (fixed key order, sorted slices) so repeated runs hash identically.
package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"

	"mediatrace/internal/planner"
	"mediatrace/internal/rebuild"
	"mediatrace/internal/validate"
	"mediatrace/internal/worker"
)

// Summary is the stable, hashable digest of one run.
type Summary struct {
	Fixture      string `json:"fixture"`
	Profile      string `json:"profile"`
	ItemCount    int    `json:"item_count"`
	Missing      int    `json:"missing"`
	Duplicates   int    `json:"duplicates"`
	MaxLateNanos int64  `json:"max_late_nanos"`
	InputBytes   int64  `json:"input_bytes"`
	OutputBytes  int64  `json:"output_bytes"`
	ByteDelta    int64  `json:"byte_delta"`
	DamageCount  int    `json:"damage_count"`
	Passed       bool   `json:"passed"`
}

// BuildSummary assembles the digest from pipeline outputs.
func BuildSummary(fixtureName string, m rebuild.Metrics, plan *planner.Plan,
	res *worker.Result, st *rebuild.State, vr validate.Report) Summary {
	profile := "none"
	if plan != nil && plan.Selected != nil {
		profile = plan.Selected.Name
	}
	return Summary{
		Fixture:      fixtureName,
		Profile:      profile,
		ItemCount:    m.ItemCount,
		Missing:      m.Missing,
		Duplicates:   m.Duplicates,
		MaxLateNanos: m.MaxLateNanos,
		InputBytes:   m.InputBytes,
		OutputBytes:  vr.OutputBytes,
		ByteDelta:    vr.ByteDelta,
		DamageCount:  len(st.Damage),
		Passed:       vr.Passed,
	}
}

// canonicalJSON serializes with sorted map keys and stable indentation.
func canonicalJSON(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Hash returns the SHA-256 of the canonical summary encoding.
func Hash(s Summary) string {
	b, err := canonicalJSON(s)
	if err != nil {
		panic(err) // Summary is a plain struct, marshal cannot fail
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// MappingHash hashes the full entry mapping so two runs can be compared at the
// item level, not only at the aggregate level.
func MappingHash(res *worker.Result) string {
	type slim struct {
		ItemID       int32  `json:"item_id"`
		Source       string `json:"source"`
		SourceOffset int64  `json:"source_offset"`
		MediaNanos   int64  `json:"media_nanos"`
		EventNanos   int64  `json:"event_nanos"`
		RTPNanos     int64  `json:"rtp_nanos"`
		LateNanos    int64  `json:"late_nanos"`
		OutputBytes  int64  `json:"output_bytes"`
		Status       string `json:"status"`
	}
	rows := make([]slim, 0, len(res.Entries))
	for _, e := range res.Entries {
		rows = append(rows, slim{
			e.ItemID, string(e.Source), e.SourceOffset, e.MediaNanos,
			e.EventNanos, e.RTPNanos, e.LateNanos, e.OutputBytes, e.Status,
		})
	}
	b, _ := canonicalJSON(rows)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// TextReport is the terminal rendering used by cmd/trace.
type TextReport struct {
	Summary     Summary
	SummaryHash string
	MapHash     string
}

// WriteText prints the human-readable trace to w.
func WriteText(w io.Writer, st *rebuild.State, m rebuild.Metrics, plan *planner.Plan,
	res *worker.Result, vr validate.Report, fixtureName string) (TextReport, error) {
	sum := BuildSummary(fixtureName, m, plan, res, st, vr)
	mapHash := MappingHash(res)
	sumHash := Hash(sum)

	fmt.Fprintf(w, "== media trace: fixture=%s ==\n", fixtureName)
	fmt.Fprintln(w, "-- item mapping (sample -> output) --")
	header := fmt.Sprintf("%-6s %-6s %-10s %-14s %-14s %-12s %-8s %-18s",
		"item", "src", "src_offset", "media_ns", "event_ns", "late_ns", "bytes", "status")
	fmt.Fprintln(w, header)
	for _, e := range res.Entries {
		fmt.Fprintf(w, "%-6d %-6s %-10d %-14d %-14d %-12d %-8d %-18s\n",
			e.ItemID, e.Source, e.SourceOffset, e.MediaNanos, e.EventNanos,
			e.LateNanos, e.OutputBytes, e.Status)
	}
	if len(res.Entries) == 0 {
		fmt.Fprintln(w, "(no entries produced)")
	}

	fmt.Fprintln(w, "-- metrics --")
	fmt.Fprintf(w, "items=%d missing=%d duplicates=%d max_late_ns=%d\n",
		m.ItemCount, m.Missing, m.Duplicates, m.MaxLateNanos)
	fmt.Fprintf(w, "input_bytes=%d output_bytes=%d byte_delta=%d\n",
		m.InputBytes, vr.OutputBytes, vr.ByteDelta)

	if plan != nil {
		fmt.Fprintln(w, "-- plan --")
		if plan.Feasible {
			fmt.Fprintf(w, "profile=%s deliver_bytes=%d budget=%d\n",
				plan.Selected.Name, plan.Selected.DeliverBytes, plan.Budget)
		} else {
			fmt.Fprintf(w, "INFEASIBLE code=%s reason=%s\n",
				plan.RejectCode, plan.RejectReason)
		}
	}

	if len(st.Damage) > 0 {
		fmt.Fprintln(w, "-- damage (recovered) --")
		dmg := append([]rebuild.TaggedDamage(nil), st.Damage...)
		sort.SliceStable(dmg, func(i, j int) bool {
			if dmg[i].Stream == dmg[j].Stream {
				return dmg[i].Offset < dmg[j].Offset
			}
			return dmg[i].Stream < dmg[j].Stream
		})
		for _, d := range dmg {
			fmt.Fprintf(w, "%-7s %s@%d %s\n", d.Stream, d.Code, d.Offset, d.Detail)
		}
	}

	if len(vr.Failures) > 0 {
		fmt.Fprintln(w, "-- validation failures --")
		for _, f := range vr.Failures {
			fmt.Fprintf(w, "%s at %s deviation=%d %s\n",
				f.Code, f.Position, f.Deviation, f.Detail)
		}
	}

	fmt.Fprintln(w, "-- stable summary --")
	canon, _ := canonicalJSON(sum)
	fmt.Fprint(w, string(canon))
	fmt.Fprintf(w, "summary_sha256=%s\n", sumHash)
	fmt.Fprintf(w, "mapping_sha256=%s\n", mapHash)
	fmt.Fprintf(w, "validation=%s\n", map[bool]string{true: "PASS", false: "FAIL"}[vr.Passed])

	return TextReport{Summary: sum, SummaryHash: sumHash, MapHash: mapHash}, nil
}
