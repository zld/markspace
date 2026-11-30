package archive

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// ScenarioSummary renders the terminal report for one job. It is the primary
// interface: byte counts, packet accounting, anomaly intervals, per-item
// verdicts, budget estimate/spend/deviation, and the manifest digest.
func ScenarioSummary(res *Result, cfg JobConfig) string {
	var b strings.Builder
	a := res.Analysis
	rec := res.Recovery
	m := res.Manifest

	budget := cfg.Budget
	if res.Manifest != nil {
		budget = res.Manifest.Params.Budget
	}
	fmt.Fprintf(&b, "joint-recovery: seed=%d scenario=%s budget=%d mode=%s\n",
		cfg.Seed, cfg.Scenario, budget, modeName(res))
	if res.Resumed {
		fmt.Fprintf(&b, "resumed from checkpoint: %v\n", res.Resumed)
	}
	fmt.Fprintf(&b, "input bytes: media=%d rtp=%d total=%d\n",
		len(res.Files.Media), len(res.Files.RTP), len(res.Files.Media)+len(res.Files.RTP))
	if a != nil {
		fmt.Fprintf(&b, "packets: received=%d ordered=%d duplicate=%d reorder=%d missing=%d bursts=%d\n",
			a.RTPStats.Received, a.RTPStats.Ordered, a.RTPStats.Duplicates,
			a.RTPStats.Reordered, a.RTPStats.Missing, a.RTPStats.Bursts)
		fmt.Fprintf(&b, "media: elements=%d clusters=%d blocks=%d unknown-size=%d tracks=%d\n",
			a.Media.Elements, len(a.Media.Clusters), len(a.Media.Blocks),
			a.Media.UnknownSized, len(a.Media.Tracks))
	}
	if rec != nil {
		fmt.Fprintf(&b, "recovery: restored=%d skipped=%d failed=%d deferred=%d\n",
			rec.RestoredCnt, rec.Skipped, rec.Failed, rec.Deferred)
		// Budget numbers are reported exactly as the manifest records them:
		// estimate = cost of every validated interval, spend = what the budget
		// admitted, deviation = the bytes left for a later run.
		if m != nil {
			fmt.Fprintf(&b, "budget: estimated=%d spent=%d deviation=%d bytes\n",
				m.Summary.BudgetEstimated, m.Summary.BudgetSpent, m.Summary.BudgetDeviation)
		} else {
			fmt.Fprintf(&b, "budget: estimated=%d spent=%d deviation=%d bytes\n",
				rec.Budget.NeededBytes, rec.Budget.SpentBytes,
				rec.Budget.NeededBytes-rec.Budget.SpentBytes)
		}
	}
	if m != nil {
		fmt.Fprintf(&b, "anomaly intervals: %d (anomalies=%d)\n", len(m.Entries), len(m.Anomalies))
		printEntries(&b, m.Entries)
		if res.ManifestSHA != "" {
			fmt.Fprintf(&b, "manifest sha256: %s\n", res.ManifestSHA)
		}
	}
	if rec != nil && res.RestoreStats.SHA256 != "" {
		fmt.Fprintf(&b, "restored output sha256: %s\n", res.RestoreStats.SHA256)
	}
	switch {
	case res.Interrupted:
		fmt.Fprintf(&b, "result: interrupted at a checkpoint; resume to finish (exit %d)\n", res.Code)
	case res.Code == ExitOK:
		fmt.Fprintf(&b, "result: complete (exit %d)\n", ExitOK)
	case res.Code == ExitCorrupt:
		fmt.Fprintf(&b, "result: input corrupted but manifest written (exit %d)\n", ExitCorrupt)
	default:
		fmt.Fprintf(&b, "result: failed (exit %d)\n", ExitFailure)
	}
	return b.String()
}

func modeName(res *Result) string {
	if res.Resumed {
		return "resume"
	}
	return "fresh"
}

// printEntries prints one line per anomaly interval with its verdict.
func printEntries(w io.Writer, entries []Entry) {
	if len(entries) == 0 {
		fmt.Fprintf(w, "  (no anomaly intervals)\n")
		return
	}
	for _, e := range entries {
		tracks := formatUints(e.Tracks)
		parts := strings.Join(e.Parts, ",")
		codes := make([]string, len(e.Codes))
		for i, c := range e.Codes {
			codes[i] = string(c)
		}
		sort.Strings(codes)
		fmt.Fprintf(w, "  [%d,%d) %-8s tracks=%s parts=%s codes=%s restored=%d skipped=%d failed=%d deferred=%d\n",
			e.Interval.Start, e.Interval.End, e.Conclusion, tracks, parts,
			strings.Join(codes, "|"), e.Restored, e.Skipped, e.Failed, e.Deferred)
		if e.Expected != "" || e.Actual != "" {
			fmt.Fprintf(w, "      expected=%q actual=%q\n", e.Expected, e.Actual)
		}
	}
}

func formatUints(in []uint64) string {
	if len(in) == 0 {
		return "-"
	}
	parts := make([]string, len(in))
	for i, v := range in {
		parts[i] = fmt.Sprintf("%d", v)
	}
	return strings.Join(parts, ",")
}
