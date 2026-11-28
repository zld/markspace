// Package index verifies keyframe index files against the results of scanning
// the raw bitstream. The scan is authoritative: an index entry is never
// allowed to stand in for a keyframe the scanner did not see.
package index

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

	"mediasync/internal/bitstream"
	"mediasync/internal/fault"
)

// MaxIndexEntries bounds how many index rows will be parsed.
const MaxIndexEntries = 1 << 20

// Entry is one line of a keyframe index file. The format is
// "sample,byte_offset,pts_ticks", one entry per line, with '#' comments.
type Entry struct {
	Sample int   `json:"sample"`
	Offset int64 `json:"offset"`
	PTS    int64 `json:"pts"`
	Line   int   `json:"line"`
}

// Index is a parsed keyframe index.
type Index struct {
	Timescale int64        `json:"timescale"`
	Entries   []Entry      `json:"entries"`
	Faults    fault.Report `json:"faults"`
}

// Parse reads an index file. Malformed lines are reported with their line
// number and skipped; parsing continues so a single bad row does not hide
// later defects.
func Parse(r io.Reader, timescale int64) (Index, error) {
	idx := Index{Timescale: timescale, Faults: fault.Report{Stage: "index"}}
	if timescale <= 0 {
		idx.Faults.Add(fault.Fault{Kind: fault.KindInvalidTimebase, Detail: "index timescale must be positive"})
		return idx, fmt.Errorf("index: timescale must be positive, got %d", timescale)
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		e, err := parseLine(text)
		if err != nil {
			idx.Faults.Add(fault.Fault{Kind: fault.KindIndexUnreadable,
				Detail: fmt.Sprintf("line %d: %v", line, err)})
			continue
		}
		e.Line = line
		idx.Entries = append(idx.Entries, e)
		if len(idx.Entries) > MaxIndexEntries {
			idx.Faults.Add(fault.Fault{Kind: fault.KindIllegalLength,
				Detail: fmt.Sprintf("index exceeds %d entries", MaxIndexEntries)})
			break
		}
	}
	if err := sc.Err(); err != nil {
		return idx, fmt.Errorf("index: read: %w", err)
	}
	if len(idx.Entries) == 0 && !idx.Faults.HasErrors() {
		idx.Faults.Add(fault.Fault{Kind: fault.KindIndexUnreadable, Detail: "index contains no entries"})
	}
	return idx, nil
}

func parseLine(s string) (Entry, error) {
	fields := strings.Split(s, ",")
	if len(fields) != 3 {
		return Entry{}, fmt.Errorf("expected 3 fields, got %d", len(fields))
	}
	var e Entry
	var err error
	e.Sample, err = strconv.Atoi(strings.TrimSpace(fields[0]))
	if err != nil || e.Sample <= 0 {
		return Entry{}, fmt.Errorf("invalid sample number %q", fields[0])
	}
	e.Offset, err = strconv.ParseInt(strings.TrimSpace(fields[1]), 10, 64)
	if err != nil || e.Offset < 0 {
		return Entry{}, fmt.Errorf("invalid byte offset %q", fields[1])
	}
	e.PTS, err = strconv.ParseInt(strings.TrimSpace(fields[2]), 10, 64)
	if err != nil || e.PTS < 0 {
		return Entry{}, fmt.Errorf("invalid pts %q", fields[2])
	}
	return e, nil
}

// Format renders an index deterministically.
func (idx Index) Format() []byte {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# keyframe index timescale=%d entries=%d\n", idx.Timescale, len(idx.Entries))
	for _, e := range idx.Entries {
		fmt.Fprintf(&buf, "%d,%d,%d\n", e.Sample, e.Offset, e.PTS)
	}
	return buf.Bytes()
}

// Check compares an index against a scanned bitstream that starts at
// baseOffset in the asset. intervalTolerance is the allowed deviation, in
// ticks, between consecutive keyframe spacings when the scan provides a
// stable interval.
//
// Every reported inconsistency locates either the offending index byte offset
// (translated back to asset coordinates) or the sample number.
func Check(idx Index, scan bitstream.ScanResult, baseOffset, intervalTolerance int64) fault.Report {
	rep := fault.Report{Stage: "index"}
	rep.Faults = append(rep.Faults, idx.Faults.Faults...)

	// Keyframe positions from the scan, the authoritative source.
	var scanned []scannedKey
	for _, u := range scan.Units {
		if u.Keyframe {
			scanned = append(scanned, scannedKey{offset: baseOffset + u.Start, order: u.Index})
		}
	}

	// Row-level classification first: duplicate rows are excluded from the
	// offset, ordering and spacing checks so one repeated line yields one
	// defect instead of a cascade.
	seenSample := map[int]bool{}
	seenOffset := map[int64]bool{}
	var checked []Entry
	for _, e := range idx.Entries {
		dup := false
		if seenSample[e.Sample] {
			rep.Add(fault.Fault{Kind: fault.KindIndexDuplicate,
				Bytes:  &fault.ByteRange{Start: e.Offset, End: e.Offset + 1},
				Detail: fmt.Sprintf("sample %d appears more than once in the index", e.Sample)})
			dup = true
		}
		seenSample[e.Sample] = true
		if seenOffset[e.Offset] {
			if !dup {
				rep.Add(fault.Fault{Kind: fault.KindIndexDuplicate,
					Bytes:  &fault.ByteRange{Start: e.Offset, End: e.Offset + 1},
					Detail: fmt.Sprintf("byte offset %d listed twice", e.Offset)})
			}
			dup = true
		}
		seenOffset[e.Offset] = true
		if !dup {
			checked = append(checked, e)
		}
	}

	matchedOffsets := map[int64]bool{}
	prev := Entry{}
	for i, e := range checked {
		if e.Sample > scan.Frames || scan.Frames == 0 {
			rep.Add(fault.Fault{Kind: fault.KindIndexOutOfRange,
				Bytes:  &fault.ByteRange{Start: e.Offset, End: e.Offset + 1},
				Detail: fmt.Sprintf("sample %d exceeds %d scanned frames", e.Sample, scan.Frames)})
		}
		offsetInRange := e.Offset >= baseOffset && e.Offset < baseOffset+scan.Scanned
		if !offsetInRange {
			rep.Add(fault.Fault{Kind: fault.KindIndexOutOfRange,
				Bytes:  &fault.ByteRange{Start: e.Offset, End: e.Offset + 1},
				Detail: fmt.Sprintf("offset outside scanned stream [%d,%d)", baseOffset, baseOffset+scan.Scanned)})
			continue
		}
		switch {
		case !isUnitStart(scan, baseOffset, e.Offset):
			rep.Add(fault.Fault{Kind: fault.KindIndexMislabeled,
				Bytes:  &fault.ByteRange{Start: e.Offset, End: e.Offset + 1},
				Detail: "index points inside a unit"})
		case !isKeyframeAt(scan, baseOffset, e.Offset):
			rep.Add(fault.Fault{Kind: fault.KindIndexMislabeled,
				Bytes:  &fault.ByteRange{Start: e.Offset, End: e.Offset + 1},
				Detail: "index marks a non-keyframe unit as a keyframe"})
		default:
			matchedOffsets[e.Offset] = true
		}
		if i > 0 && e.Sample < prev.Sample {
			rep.Add(fault.Fault{Kind: fault.KindIndexDuplicate,
				Bytes:  &fault.ByteRange{Start: e.Offset, End: e.Offset + 1},
				Detail: fmt.Sprintf("sample order regresses from %d to %d", prev.Sample, e.Sample)})
		}
		if i > 0 && e.PTS < prev.PTS {
			rep.Add(fault.Fault{Kind: fault.KindRegression,
				Ticks:  &fault.TickRange{Start: e.PTS, End: prev.PTS, Base: fmt.Sprintf("%d/1", idx.Timescale)},
				Detail: fmt.Sprintf("pts regresses from %d to %d", prev.PTS, e.PTS)})
		}
		prev = e
	}

	// Keyframes the scan found but the index omits are index defects
	// too, but the scan result still counts as keyframes for the report.
	for _, k := range scanned {
		if !matchedOffsets[k.offset] {
			rep.Add(fault.Fault{Kind: fault.KindIndexMislabeled, Severity: fault.SevWarning,
				Bytes:  &fault.ByteRange{Start: k.offset, End: k.offset + 1},
				Detail: "scanned keyframe is absent from the index"})
		}
	}

	// Interval deviation is judged on presentation time, not byte distance:
	// encoded keyframes legitimately vary in size. The scan does not decode
	// PTS, so the index's own pts column provides spacings and each outlier
	// is located at that entry's offset.
	var spacings []int64
	var spacingAt []Entry
	prevPTS := int64(-1)
	for _, e := range checked {
		if prevPTS >= 0 && isKeyframeAt(scan, baseOffset, e.Offset) {
			spacings = append(spacings, e.PTS-prevPTS)
			spacingAt = append(spacingAt, e)
		}
		if isKeyframeAt(scan, baseOffset, e.Offset) {
			prevPTS = e.PTS
		}
	}
	if len(spacings) >= 2 {
		median := medianInt64(spacings)
		for i, s := range spacings {
			if absInt64(s-median) > intervalTolerance {
				e := spacingAt[i]
				rep.Add(fault.Fault{Kind: fault.KindIndexInterval,
					Bytes:  &fault.ByteRange{Start: e.Offset, End: e.Offset + 1},
					Detail: fmt.Sprintf("keyframe pts spacing %d deviates from median %d by %d", s, median, absInt64(s-median))})
			}
		}
	}
	return rep
}

// scannedKey is a keyframe located by the bitstream scan.
type scannedKey struct {
	offset int64
	order  int
}

func isUnitStart(scan bitstream.ScanResult, base, offset int64) bool {
	rel := offset - base
	for _, u := range scan.Units {
		if u.Start == rel {
			return true
		}
	}
	return false
}

func isKeyframeAt(scan bitstream.ScanResult, base, offset int64) bool {
	rel := offset - base
	for _, u := range scan.Units {
		if u.Start == rel && u.Keyframe && u.Complete {
			return true
		}
	}
	return false
}

func medianInt64(v []int64) int64 {
	s := append([]int64(nil), v...)
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s[len(s)/2]
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
