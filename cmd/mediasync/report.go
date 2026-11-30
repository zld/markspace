package main

import (
	"fmt"
	"strings"

	"mediasync/pipeline"
	"mediasync/store"
)

// assertScenario encodes the acceptance rules per fixture family:
//   - normal & late_wrap: COMMITTED, zero verification errors, zero new dupes.
//   - duplicate:          COMMITTED, duplicates found, no growth on rerun.
//   - truncated & missing: NOT committed, structured errors with offsets.
func assertScenario(sc pipeline.Scenario, first, second *pipeline.JobReport) bool {
	switch sc {
	case pipeline.ScenNormal, pipeline.ScenLateWrap:
		if first.Stage != store.StageCommitted {
			return false
		}
		if len(first.Errors) != 0 || first.VerificationOK != true {
			return false
		}
		if second.NewDuplicates != 0 || first.NewDuplicates != 0 {
			return false
		}
		if sc == pipeline.ScenLateWrap && first.Replay == nil {
			return false // replay evidence is mandatory for the late scenario
		}
		return true
	case pipeline.ScenDuplicate:
		if first.Stage != store.StageCommitted {
			return false
		}
		if first.DuplicateTotal == 0 {
			return false // duplicate content must actually be detected
		}
		// Rerun must not add duplicate rows.
		return second.NewDuplicates == 0
	case pipeline.ScenTruncated, pipeline.ScenMissing:
		if first.Stage == store.StageCommitted {
			return false // corrupt inputs must never commit
		}
		if len(first.Errors) == 0 || first.Errors[0].Category == "" {
			return false
		}
		if sc == pipeline.ScenTruncated && first.Errors[0].Offset < 0 {
			return false // truncation must carry a byte offset
		}
		return true
	default:
		return false
	}
}

func printReport(sc pipeline.Scenario, first, second *pipeline.JobReport) {
	var b strings.Builder
	fmt.Fprintf(&b, "scenario=%-10s stage=%-9s\n", sc, first.Stage)
	fmt.Fprintf(&b, "  transitions: %s\n", joinStages(first.Transitions))
	fmt.Fprintf(&b, "  manifest segments=%d  silence intervals=%d  fingerprint rows=%d\n",
		first.SegmentCount, first.SilenceCount, first.FingerprintRows)
	fmt.Fprintf(&b, "  duplicate total=%d  new duplicates (this invocation)=%d  new duplicates (re-invocation)=%d\n",
		first.DuplicateTotal, first.NewDuplicates, second.NewDuplicates)
	if first.Replay != nil {
		r := first.Replay
		fmt.Fprintf(&b, "  replay: late sample=%d source=%s -> restart segment=%d event=%d unifiedNS=%d recomputed=%d\n",
			r.LateSample, r.LateSource, r.RestartSegment, r.RestartEvent, r.RestartUnifiedNS, r.Recomputed)
	}
	if len(first.Errors) > 0 {
		for _, e := range first.Errors {
			fmt.Fprintf(&b, "  error: category=%s source=%s offset=%d sample=%d msg=%s\n",
				e.Category, e.Source, e.Offset, e.Sample, e.Message)
		}
	}
	fmt.Fprintf(&b, "  verification errors=%d  committed=%t\n",
		len(first.Errors), first.Stage == store.StageCommitted)
	fmt.Print(b.String())
}

func joinStages(ts []store.Transition) string {
	stages := make([]string, 0, len(ts))
	for _, tr := range ts {
		stages = append(stages, string(tr.To))
	}
	return strings.Join(stages, " -> ")
}
