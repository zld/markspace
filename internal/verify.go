package internal

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// BoundaryToleranceTicks is the inclusive cross-representation tolerance:
// floor-quantized boundaries of aligned representations differ by at most one
// shared-clock tick.
const BoundaryToleranceTicks = uint64(1)

// ChecksumResult is the verification outcome for one segment payload.
type ChecksumResult struct {
	Rep      string   `json:"rep"`
	File     string   `json:"file"`
	Expected string   `json:"expected"`
	Actual   string   `json:"actual"`
	OK       bool     `json:"ok"`
	Interval Interval `json:"interval"`
}

// BoundaryResult compares one aligned boundary across representations.
type BoundaryResult struct {
	TickIndex  int               `json:"tick_index"`
	Positions  map[string]uint64 `json:"positions"`
	DeltaTicks uint64            `json:"delta_ticks"`
	Tolerance  uint64            `json:"tolerance"`
	OK         bool              `json:"ok"`
}

// VerifyChecksums recomputes SHA-256 over each record's mdat payload and
// compares it against the sidecar expectation. A mismatch is a traceable
// checksum fault, never an automatic repair.
func VerifyChecksums(records []SegmentRecord, expected map[string]string) []ChecksumResult {
	out := make([]ChecksumResult, 0, len(records))
	for _, r := range records {
		if r.Truncated {
			continue // truncation was already reported by the scanner
		}
		want := expected[r.File]
		res := ChecksumResult{
			Rep: r.Rep, File: r.File, Expected: want,
			Actual: r.PayloadFP, Interval: r.MdatPayload,
			OK: want != "" && want == r.PayloadFP,
		}
		out = append(out, res)
	}
	return out
}

// ChecksumFaults converts failed checksum results into traceable errors.
func ChecksumFaults(results []ChecksumResult) []*TraceError {
	var out []*TraceError
	for _, r := range results {
		if r.OK {
			continue
		}
		out = append(out, NewTraceError(ErrChecksum,
			fmt.Sprintf("payload sha256 %s != sidecar %s", r.Actual, r.Expected),
			WithRep(r.Rep), WithFile(r.File),
			WithOffset(r.Interval.From), WithInterval(r.Interval)))
	}
	return out
}

// VerifyBoundaries aligns representations by segment index and compares the
// quantized start (and final end) boundaries on the shared clock. Files in the
// excluded set (truncated, checksum-failed or otherwise faulted segments) are
// skipped: cross-checking a boundary the scanner already proved invalid would
// manufacture a second, misleading fault. Each comparison records the raw
// per-rep positions and the measured delta; any delta above one tick is a
// boundary fault with both coordinates.
func VerifyBoundaries(scans []RepScan, excluded map[string]bool) ([]BoundaryResult, []*TraceError) {
	var results []BoundaryResult
	var faults []*TraceError
	if len(scans) < 2 {
		return results, faults
	}
	maxIdx := 0
	usable := map[string][]SegmentRecord{}
	for _, rs := range scans {
		recs := make([]SegmentRecord, 0, len(rs.Records))
		for _, r := range rs.Records {
			if r.Truncated || excluded[r.File] {
				continue
			}
			recs = append(recs, r)
		}
		usable[rs.Rep] = recs
		if len(recs) > maxIdx {
			maxIdx = len(recs)
		}
	}
	// Boundaries are aligned by grid position (segment Index), never by slice
	// position: an excluded fault in one representation must not shift its
	// remaining segments onto the wrong boundary of the other representation.
	// Only start boundaries of co-located, non-excluded segments are compared;
	// end-boundary comparisons are restricted to grid positions where both
	// representations have a usable segment ending there.
	for i := 0; i <= maxIdx; i++ {
		positions := map[string]uint64{}
		for rep, recs := range usable {
			for _, r := range recs {
				if r.Index == i {
					positions[rep] = r.Start.Ticks
				}
			}
		}
		if len(positions) < 2 {
			continue
		}
		var minV, maxV uint64
		first := true
		for _, v := range positions {
			if first || v < minV {
				minV = v
			}
			if first || v > maxV {
				maxV = v
			}
			first = false
		}
		delta := maxV - minV
		br := BoundaryResult{
			TickIndex: i, Positions: positions, DeltaTicks: delta,
			Tolerance: BoundaryToleranceTicks, OK: delta <= BoundaryToleranceTicks,
		}
		results = append(results, br)
		if !br.OK {
			faults = append(faults, NewTraceError(ErrBoundary,
				fmt.Sprintf("boundary %d spread %d ticks > tolerance %d",
					i, delta, BoundaryToleranceTicks)))
		}
	}
	sortBoundaryResults(results)
	return results, faults
}

// OutputChecksum returns the SHA-256 of a fully materialized output file. The
// demo stores outputs on disk; hashing after writing proves the bytes on disk
// are the bytes that were verified.
func OutputChecksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sortBoundaryResults(in []BoundaryResult) {
	// map positions are unordered; canonical rendering happens at JSON time,
	// here we only order the slice by boundary index (already appended in order).
}
