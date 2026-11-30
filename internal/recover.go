package internal

import (
	"os"
	"path/filepath"
)

// RecoverPlan describes what one resume run will do per representation.
type RecoverPlan struct {
	Rep            string `json:"rep"`
	ResumeIndex    int    `json:"resume_index"`    // first index that must be redone
	ResumeTick     uint64 `json:"resume_tick"`     // last verified shared-clock boundary
	ReusedSegments int    `json:"reused_segments"` // verified outputs kept untouched
	RedoneSegments []int  `json:"redone_segments"` // indexes rebuilt in this run
}

// RecoverReport is the complete outcome of an interrupted/failed run resume.
type RecoverReport struct {
	Plans       map[string]RecoverPlan `json:"plans"`
	ReusedTotal int                    `json:"reused_total"`
	RedoneTotal int                    `json:"redone_total"`
	OutputSHA   map[string]string      `json:"output_sha"`
	Faults      []*TraceError          `json:"faults"`
}

// Packer abstracts the packaging side so the library never decodes/re-encodes
// media: a valid input segment is copied byte-for-byte to its output path and
// the materialized checksum is returned. Tests substitute an in-memory fake.
type Packer interface {
	Pack(rep, inPath string, data []byte) (outPath string, out []byte, err error)
}

// Recover resumes packaging per representation: verified/completed segments
// are never repeated; everything at or after the last good boundary is redone
// until the next fault. Other representations keep their verified products
// even when one representation is faulted. sources maps relative input paths
// to their exact bytes.
func Recover(ix *SegmentIndex, scans *ScanResult, expectedFP map[string]string,
	sources map[string][]byte, packer Packer) (*RecoverReport, []*TraceError) {

	rep := &RecoverReport{
		Plans:     map[string]RecoverPlan{},
		OutputSHA: map[string]string{},
	}
	var faults []*TraceError

	checksums := VerifyChecksums(flattenRecords(scans), expectedFP)
	checkFailed := map[string]bool{}
	for _, cr := range checksums {
		if !cr.OK {
			checkFailed[cr.Rep+"\x00"+cr.File] = true
		}
	}
	faults = append(faults, ChecksumFaults(checksums)...)
	faults = append(faults, scans.Faults...)

	for _, rs := range scans.Reps {
		// Without a verified boundary the safe resume point is the very first
		// segment; a completed boundary moves it past that segment.
		plan := RecoverPlan{Rep: rs.Rep, ResumeIndex: 0}
		if last := ix.LastVerified(rs.Rep); last != nil {
			plan.ResumeIndex = last.Index + 1
			plan.ResumeTick = last.EndTick
			plan.ReusedSegments = ix.CountVerified(rs.Rep)
		}
		// A blocking fault (truncation/checksum) stops materialization at its
		// own index; segments before it that are at or past the resume boundary
		// are still healthy and must be packed rather than skipped wholesale.
		blockAt := len(rs.Records)
		for _, r := range rs.Records {
			if r.Truncated || checkFailed[r.Rep+"\x00"+r.File] {
				if r.Index < blockAt {
					blockAt = r.Index
				}
			}
		}
		for _, r := range rs.Records {
			if r.Index < plan.ResumeIndex {
				continue // already verified in a previous run
			}
			if r.Index >= blockAt {
				if r.Truncated || checkFailed[r.Rep+"\x00"+r.File] {
					ix.SetState(r.Rep, r.File, StateFaulted)
				}
				break // nothing at or beyond the first blocking fault is safe
			}
			data := sources[r.File]
			outPath, out, err := packer.Pack(r.Rep, r.File, data)
			if err != nil {
				faults = append(faults, NewTraceError(ErrUnsupported,
					"pack failed: "+err.Error(), WithRep(r.Rep), WithFile(r.File)))
				break
			}
			sha := OutputChecksum(out)
			ix.SetState(r.Rep, r.File, StateCompleted)
			ix.SetOutputSHA(r.Rep, r.File, sha)
			rep.OutputSHA[outPath] = sha
			plan.RedoneSegments = append(plan.RedoneSegments, r.Index)
		}
		rep.Plans[rs.Rep] = plan
		rep.ReusedTotal += plan.ReusedSegments
		rep.RedoneTotal += len(plan.RedoneSegments)
	}
	rep.Faults = sortFaults(faults)
	return rep, sortFaults(faults)
}

// flattenRecords returns every non-nil record across representations.
func flattenRecords(scans *ScanResult) []SegmentRecord {
	var out []SegmentRecord
	for _, rs := range scans.Reps {
		out = append(out, rs.Records...)
	}
	return out
}

// DiskPacker materializes outputs under an output root, preserving the input
// relative path. Writes go to a temp file first so an interrupted write never
// leaves a partial output that could be mistaken for a verified one.
type DiskPacker struct {
	Root string
}

// Pack copies a segment into the output directory atomically (temp+rename).
func (d *DiskPacker) Pack(rep, inPath string, data []byte) (string, []byte, error) {
	outPath := filepath.Join(d.Root, filepath.FromSlash(inPath))
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", nil, err
	}
	tmp := outPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return "", nil, err
	}
	if err := os.Rename(tmp, outPath); err != nil {
		return "", nil, err
	}
	return inPath, data, nil
}
