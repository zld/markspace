package internal

import (
	"sort"
)

// SegmentRecord is the scanner's per-segment evidence: parsed metadata,
// fingerprints and the exact boundaries on the shared clock.
type SegmentRecord struct {
	Rep         string      `json:"rep"`
	File        string      `json:"file"`
	Index       int         `json:"index"`
	Sequence    uint32      `json:"sequence"`
	TfdtRaw     uint64      `json:"tfdt_raw"`
	Timescale   uint32      `json:"timescale"`
	Start       ClockTick   `json:"start"`
	End         ClockTick   `json:"end"`
	ContentFP   string      `json:"content_fp"`
	PayloadFP   string      `json:"payload_fp"`
	MdatPayload Interval    `json:"mdat_payload"`
	Offset      int64       `json:"moof_offset"`
	Truncated   bool        `json:"truncated"`
	TruncErr    *TraceError `json:"-"`
}

// SegmentInput is one file handed to the scanner.
type SegmentInput struct {
	Rep       string
	File      string
	Index     int
	Data      []byte
	Timescale uint32
	// ExpectedPayloadFP is the checksum sidecar hash; verification itself lives
	// in verify.go, the scanner only records mismatches it is asked to surface.
	ExpectedPayloadFP string
}

// RepScan is one representation's ordered result.
type RepScan struct {
	Rep      string          `json:"rep"`
	Records  []SegmentRecord `json:"records"`
	Faults   []*TraceError   `json:"faults"`
	FirstBad int64           `json:"first_bad_offset"`
}

// ScanResult is the whole group's scan output. Records are sorted
// deterministically (rep, index) so repeated scans hash identically.
type ScanResult struct {
	Reps     []RepScan     `json:"reps"`
	Faults   []*TraceError `json:"faults"`
	FirstBad int64         `json:"first_bad_offset"`
}

// Scanner scans one group's segments onto the shared clock. It is stateless
// across groups and safe for concurrent use on distinct groups.
type Scanner struct {
	clock *Clock
}

// NewScanner returns a scanner on the package's shared RTP clock.
func NewScanner() *Scanner { return &Scanner{clock: NewClock()} }

// Clock exposes the shared clock for callers that need direct conversions.
func (s *Scanner) Clock() *Clock { return s.clock }

// Scan parses every input, records per-segment evidence and checks mfhd
// sequence integrity plus tfdt monotonicity per representation. Parse-level
// faults (truncation, missing boxes) are recorded against the representation
// and the segment is marked, never silently dropped or repaired.
func (s *Scanner) Scan(inputs []SegmentInput) *ScanResult {
	byRep := map[string][]SegmentRecord{}
	var repOrder []string
	var faults []*TraceError
	firstBad := int64(-1)

	addFault := func(f *TraceError) {
		if f.Representation == "" {
			f.Representation = "?"
		}
		faults = append(faults, f)
		if firstBad < 0 || (f.Offset >= 0 && f.Offset < firstBad) {
			firstBad = f.Offset
		}
	}

	for _, in := range inputs {
		if _, ok := byRep[in.Rep]; !ok {
			repOrder = append(repOrder, in.Rep)
		}
		rec := SegmentRecord{
			Rep: in.Rep, File: in.File, Index: in.Index,
			Timescale: in.Timescale, ContentFP: ContentFingerprint(in.Data),
		}
		pf, perr := ParseFile(in.File, in.Data)
		if perr != nil {
			te := asTrace(perr)
			te.File = in.File
			te.Representation = in.Rep
			rec.Truncated = true
			rec.TruncErr = te
			addFault(te)
			byRep[in.Rep] = append(byRep[in.Rep], rec)
			continue
		}
		seg := pf.Segment
		rec.Sequence = seg.Sequence
		rec.TfdtRaw = seg.TfdtRaw
		rec.MdatPayload = seg.MdatPayload
		rec.Offset = seg.Moof.Offset
		rec.PayloadFP = ContentFingerprint(in.Data[seg.MdatPayload.From:seg.MdatPayload.To])
		rec.Start = s.clock.Convert(seg.TfdtRaw, uint64(in.Timescale))
		endRaw := seg.TfdtRaw + segmentDuration(in.Data, seg)
		rec.End = s.clock.Convert(endRaw, uint64(in.Timescale))
		byRep[in.Rep] = append(byRep[in.Rep], rec)
	}

	out := &ScanResult{FirstBad: firstBad}
	for _, rep := range repOrder {
		recs := byRep[rep]
		sort.SliceStable(recs, func(i, j int) bool { return recs[i].Index < recs[j].Index })
		rs := RepScan{Rep: rep, Records: recs, FirstBad: -1}
		rs.Faults = s.checkSequence(rep, recs)
		rs.Faults = append(rs.Faults, s.checkTfdt(rep, recs)...)
		for _, f := range rs.Faults {
			faults = append(faults, f)
			if firstBad < 0 || (f.Offset >= 0 && f.Offset < firstBad) {
				firstBad = f.Offset
			}
			if rs.FirstBad < 0 || (f.Offset >= 0 && f.Offset < rs.FirstBad) {
				rs.FirstBad = f.Offset
			}
		}
		out.Reps = append(out.Reps, rs)
	}
	sort.SliceStable(out.Reps, func(i, j int) bool { return out.Reps[i].Rep < out.Reps[j].Rep })
	out.Faults = sortFaults(faults)
	out.FirstBad = firstBad
	return out
}

// checkSequence reports mfhd gaps and duplicates in index order.
func (s *Scanner) checkSequence(rep string, recs []SegmentRecord) []*TraceError {
	var out []*TraceError
	var prev uint32
	havePrev := false
	seen := map[uint32]string{}
	for _, r := range recs {
		if r.Truncated {
			continue
		}
		if prior, dup := seen[r.Sequence]; dup {
			out = append(out, NewTraceError(ErrSequenceDuplicate,
				"mfhd sequence "+itoa(uint64(r.Sequence))+" already used by "+prior,
				WithRep(rep), WithFile(r.File), WithOffset(r.Offset)))
		}
		seen[r.Sequence] = r.File
		if havePrev && r.Sequence > prev+1 {
			out = append(out, NewTraceError(ErrSequenceGap,
				"mfhd jumps from "+itoa(uint64(prev))+" to "+itoa(uint64(r.Sequence))+
					" (missing "+itoa(uint64(prev+1))+")",
				WithRep(rep), WithFile(r.File), WithOffset(r.Offset),
				WithInterval(Interval{From: r.Offset, To: r.Offset + 1})))
		}
		prev = r.Sequence
		havePrev = true
	}
	return out
}

// checkTfdt reports any non-monotonic baseMediaDecodeTime with both raw values.
func (s *Scanner) checkTfdt(rep string, recs []SegmentRecord) []*TraceError {
	var out []*TraceError
	var prevRaw uint64
	var prevRec *SegmentRecord
	for i := range recs {
		r := &recs[i]
		if r.Truncated {
			continue
		}
		if prevRec != nil && r.TfdtRaw <= prevRaw {
			out = append(out, NewTraceError(ErrTfdtBackstep,
				"tfdt regressed from "+itoa(prevRaw)+" to "+itoa(r.TfdtRaw),
				WithRep(rep), WithFile(r.File), WithOffset(r.Offset),
				WithInterval(Interval{From: r.Offset, To: r.Offset + 1})))
		}
		prevRaw = r.TfdtRaw
		prevRec = r
	}
	return out
}

// sortFaults gives manifests a stable order: rep, file, offset, code.
func sortFaults(in []*TraceError) []*TraceError {
	sort.SliceStable(in, func(i, j int) bool {
		a, b := in[i], in[j]
		if a.Representation != b.Representation {
			return a.Representation < b.Representation
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Offset != b.Offset {
			return a.Offset < b.Offset
		}
		return a.Code < b.Code
	})
	return in
}

func asTrace(err error) *TraceError {
	if te, ok := err.(*TraceError); ok {
		cp := *te
		return &cp
	}
	return NewTraceError(ErrUnsupported, err.Error())
}
