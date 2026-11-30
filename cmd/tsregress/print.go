package main

import (
	"fmt"
	"os"
	"sort"

	"tsregress/internal/fault"
	"tsregress/internal/rendition"
)

// printer centralises quiet-mode handling so every line is suppressed in
// quiet mode except the final summary counts.
type printer struct{ quiet bool }

func newPrinter(quiet bool) *printer { return &printer{quiet: quiet} }

func (p *printer) printf(format string, args ...interface{}) {
	if p.quiet {
		return
	}
	fmt.Fprintf(os.Stdout, format, args...)
}

// printSummary writes the terminal summary: counts first, then the anomaly
// list, then a compact per-segment evidence table.
func printSummary(h *printer, runs []renditionRun, rep rendition.Report) {
	var tot struct {
		packets, dup, reordered, lost, late uint64
		ts, syncErr, truncated              uint64
		ccDup, ccGap, ccJump, gapPackets    uint64
		pcr, wraps, regressions, overflows  uint64
		psiVersions, psiCRC                 int
		anomalies                           int
		bytesRead                           int64
	}
	for _, r := range runs {
		s := r.summary
		tot.packets += s.PacketTotal
		tot.dup += s.RTPDuplicates
		tot.reordered += s.RTPReordered
		tot.lost += s.RTPLost
		tot.late += s.RTPLate
		tot.ts += s.TSPackets
		tot.syncErr += s.SyncErrors
		tot.truncated += s.Truncated
		tot.ccDup += s.CCDuplicates
		tot.ccGap += s.CCGaps
		tot.ccJump += s.CCJumps
		tot.gapPackets += s.GapPackets
		tot.pcr += s.PCRCount
		tot.wraps += s.PCRWraps
		tot.regressions += s.PCRRegressions
		tot.overflows += s.PCROverflows
		tot.psiVersions += s.PSIVersions
		tot.psiCRC += s.PSICRCErrors
		tot.anomalies += s.Anomalies
		tot.bytesRead += s.BytesRead
	}
	fmt.Printf("\n== summary ==\n")
	fmt.Printf("packets total        %d\n", tot.packets)
	fmt.Printf("rtp duplicates       %d\n", tot.dup)
	fmt.Printf("rtp reordered        %d\n", tot.reordered)
	fmt.Printf("rtp lost             %d\n", tot.lost)
	fmt.Printf("rtp late             %d\n", tot.late)
	fmt.Printf("ts packets           %d\n", tot.ts)
	fmt.Printf("ts sync errors       %d\n", tot.syncErr)
	fmt.Printf("ts truncated         %d\n", tot.truncated)
	fmt.Printf("cc duplicates        %d\n", tot.ccDup)
	fmt.Printf("cc gaps              %d\n", tot.ccGap)
	fmt.Printf("cc jumps             %d\n", tot.ccJump)
	fmt.Printf("cc gap packets       %d\n", tot.gapPackets)
	fmt.Printf("pcr samples          %d\n", tot.pcr)
	fmt.Printf("pcr wraps            %d\n", tot.wraps)
	fmt.Printf("pcr regressions      %d\n", tot.regressions)
	fmt.Printf("pcr overflows        %d\n", tot.overflows)
	fmt.Printf("psi versions         %d\n", tot.psiVersions)
	fmt.Printf("psi crc errors       %d\n", tot.psiCRC)
	fmt.Printf("anomaly intervals    %d\n", tot.anomalies)
	fmt.Printf("segment issues       %d\n", len(rep.Issues))
	fmt.Printf("bytes read           %d\n", tot.bytesRead)

	if !h.quiet {
		printAnomalies(runs)
		printDiagnostics(runs)
		printEvidence(rep)
	}
}

// printAnomalies prints a bounded, deduplicated view of the event list.
func printAnomalies(runs []renditionRun) {
	var all []fault.Event
	for _, r := range runs {
		all = append(all, r.summary.Events...)
	}
	sort.Stable(fault.List(all))
	fmt.Printf("\n== anomaly list (%d events) ==\n", len(all))
	const limit = 40
	byCode := map[fault.Code]int{}
	for i, e := range all {
		byCode[e.Code]++
		if i >= limit {
			continue
		}
		loc := fmt.Sprintf("ordinal %d", e.Ordinal)
		if e.PIDKnown {
			loc += fmt.Sprintf(" pid 0x%x", e.PID)
		}
		if e.PacketOffset >= 0 {
			loc += fmt.Sprintf(" offset %d", e.PacketOffset)
		}
		fmt.Printf("  %-22s %-6s %-10s %s — %s\n",
			e.Code, e.Severity, e.Recovery, loc, e.Detail)
	}
	if len(all) > limit {
		fmt.Printf("  ... %d more\n", len(all)-limit)
	}
}

// printEvidence prints the per-segment measurement table.
func printEvidence(rep rendition.Report) {
	if len(rep.Segments) == 0 {
		return
	}
	fmt.Printf("\n== segments ==\n")
	for _, s := range rep.Segments {
		for _, t := range s.Tracks {
			line := fmt.Sprintf("  %-6s %-6s claimed=%4dms declared=%4dms measured=%4dms",
				s.Rendition, t.Track, t.ClaimedNS/1e6, t.DeclaredNS/1e6, t.MeasuredNS/1e6)
			if t.Track == "video" {
				line += fmt.Sprintf(" bias=%s/%s frames=%d period=%s framehash=%s content=%s ymean=%.1f ysd=%.1f",
					fmtNS(t.StartBiasNS), fmtNS(t.EndBiasNS),
					t.Frames, fmtNS(t.FramePeriodNS), shortHash(t.FrameHash),
					shortHash(t.ContentHash), t.PixelMean, t.PixelStddev)
			}
			if t.LoudnessLUFS != 0 || t.TruePeakDBFS != 0 {
				line += fmt.Sprintf(" lufs=%.1f peak=%.1fdBFS", t.LoudnessLUFS, t.TruePeakDBFS)
			}
			fmt.Println(line)
		}
	}
	for _, e := range rep.Issues {
		fmt.Printf("  ISSUE %s %s — %s\n", e.Code, e.Track, e.Detail)
	}
	if len(rep.Affected) > 0 {
		fmt.Printf("\n== affected tracks ==\n")
		for _, a := range rep.Affected {
			fmt.Printf("  %-6s %-6s %s..%s %d event(s) %v\n",
				a.Rendition, a.Track, fmtNS(a.FromNS), fmtNS(a.ToNS), a.Count, a.Codes)
		}
	}
	for _, l := range rep.Limitations {
		fmt.Printf("  LIMIT %s\n", l)
	}
}

// printDiagnostics prints per-rendition alignment and audio measurements,
// which are not part of the segment issue table.
func printDiagnostics(runs []renditionRun) {
	fmt.Printf("\n== diagnostics ==\n")
	for _, r := range runs {
		var alignMax, period int64
		var lufs, peak float64
		n := 0
		for _, e := range r.evidence {
			if !e.Decoded {
				continue
			}
			if e.AlignmentErrNS > alignMax {
				alignMax = e.AlignmentErrNS
			}
			if e.FramePeriodNS > period {
				period = e.FramePeriodNS
			}
			lufs += e.LoudnessLUFS
			peak += e.TruePeakDBFS
			n++
		}
		if n == 0 {
			continue
		}
		ok := "ok"
		if period > 0 && alignMax > period {
			ok = "EXCEEDS-FRAME"
		}
		fmt.Printf("  %-6s alignment max=%dns frame=%dns %s  loudness=%.1f LUFS peak=%.1f dBFS\n",
			r.summary.Rendition, alignMax, period, ok, lufs/float64(n), peak/float64(n))
	}
}

func fmtNS(ns int64) string {
	return fmt.Sprintf("%dms", ns/1e6)
}

func shortHash(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}
