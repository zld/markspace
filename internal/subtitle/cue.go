// Package subtitle parses SRT and WebVTT cue files into the canonical
// timebase.
//
// The parsers are strict: malformed timestamps, negative durations and
// overlapping cues are reported as structured errors that carry the one-based
// source line number. Nothing is silently clamped or reordered. Successfully
// parsed cues are still returned alongside the errors so callers can render a
// diagnostic listing, but a caller must not treat a non-nil error as usable
// output.
package subtitle

import (
	"bufio"
	"io"
	"strings"

	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

// Cue is one subtitle entry in canonical ticks.
type Cue struct {
	// Index is the one-based position of the cue in the source document,
	// counted after skipping blank lines and structural blocks. It is not
	// the numeric label an SRT file may carry.
	Index int
	// Start and End are canonical ticks; End is exclusive.
	Start int64
	End   int64
	// Text is the cue payload joined with '\n'; trailing spaces are kept
	// because some delivery pipelines rely on them.
	Text string
	// StartLine and EndLine are the one-based lines holding the timestamps.
	StartLine int
	EndLine   int
}

// Limits bounds parser resource use so a malicious or corrupt input cannot
// exhaust memory.
type Limits struct {
	// MaxCues is the largest number of cues accepted.
	MaxCues int
	// MaxLineBytes is the longest physical line accepted, excluding the
	// newline.
	MaxLineBytes int
	// MaxBytes is the largest total input accepted.
	MaxBytes int64
}

// DefaultLimits returns conservative limits for delivery-sized subtitle
// files: 100k cues, 64 KiB per line, 64 MiB total.
func DefaultLimits() Limits {
	return Limits{MaxCues: 100000, MaxLineBytes: 64 << 10, MaxBytes: 64 << 20}
}

// line is one physical source line with its one-based number.
type line struct {
	no   int
	text string
}

// readLines splits r into physical lines, enforcing the byte and line-size
// limits. It returns the lines read before any limit error.
func readLines(r io.Reader, lim Limits) ([]line, error) {
	if lim.MaxLineBytes <= 0 || lim.MaxBytes <= 0 {
		return nil, mserr.New(mserr.OutOfBounds, "subtitle.read", "invalid limits")
	}
	br := bufio.NewReaderSize(io.LimitReader(r, lim.MaxBytes+1), 64<<10)
	var out []line
	var total int64
	no := 0
	for {
		s, err := br.ReadString('\n')
		if len(s) > 0 {
			no++
			total += int64(len(s))
			if total > lim.MaxBytes {
				return out, mserr.New(mserr.OutOfBounds, "subtitle.read", "input exceeds %d bytes", lim.MaxBytes)
			}
			trimmed := strings.TrimSuffix(s, "\n")
			trimmed = strings.TrimSuffix(trimmed, "\r")
			if len(trimmed) > lim.MaxLineBytes {
				return out, mserr.New(mserr.OutOfBounds, "subtitle.read", "line exceeds %d bytes", lim.MaxLineBytes).WithLine(no)
			}
			out = append(out, line{no: no, text: trimmed})
		}
		if err != nil {
			if err == io.EOF {
				return out, nil
			}
			return out, mserr.New(mserr.TruncatedInput, "subtitle.read", "read failed: %v", err)
		}
	}
}

// timestamp converts a parsed wall-clock timestamp to canonical ticks.
// exactlyThreeDigits enforces the fractional part width.
func timestamp(tb clock.Timebase, hh, mm, ss, ms int, lineNo int, strictComma bool, raw string) (int64, error) {
	if mm >= 60 || ss >= 60 {
		return 0, mserr.New(mserr.InvalidTime, "subtitle.timestamp", "minutes/seconds out of range in %q", raw).WithLine(lineNo)
	}
	if ms < 0 || ms >= 1000 {
		return 0, mserr.New(mserr.InvalidTime, "subtitle.timestamp", "milliseconds out of range in %q", raw).WithLine(lineNo)
	}
	if hh < 0 {
		return 0, mserr.New(mserr.InvalidTime, "subtitle.timestamp", "negative hours in %q", raw).WithLine(lineNo)
	}
	totalMS := ((int64(hh)*60+int64(mm))*60+int64(ss))*1000 + int64(ms)
	tick, err := tb.Convert(totalMS, 1000)
	if err != nil {
		return 0, err
	}
	return tick, nil
}

// checkCues reports overlaps between successive cues after sorting by start.
// It does not mutate cues. Every overlapping pair is reported with both
// source line numbers.
func checkCues(cues []Cue) error {
	if len(cues) < 2 {
		return nil
	}
	order := make([]int, len(cues))
	for i := range order {
		order[i] = i
	}
	// Insertion sort is fine at delivery sizes and keeps determinism.
	for i := 1; i < len(order); i++ {
		for j := i; j > 0; j-- {
			a, b := cues[order[j-1]], cues[order[j]]
			if a.Start < b.Start || (a.Start == b.Start && a.StartLine <= b.StartLine) {
				break
			}
			order[j-1], order[j] = order[j], order[j-1]
		}
	}
	var list mserr.List
	var prevEnd int64 = -1
	var prev Cue
	var have bool
	for _, idx := range order {
		c := cues[idx]
		if have && c.Start < prevEnd {
			list.Add(mserr.New(mserr.Overlap, "subtitle.cues",
				"cue starting at line %d overlaps cue ending at line %d (%d < %d)",
				c.StartLine, prev.EndLine, c.Start, prevEnd).
				WithLine(c.StartLine).
				WithTick(c.Start).
				WithRange(prev.Start, prevEnd))
		}
		if !have || c.End > prevEnd {
			prev, prevEnd, have = c, c.End, true
		}
	}
	return list.Err()
}

// finalize validates cue ordering constraints and aggregates errors.
func finalize(cues []Cue) error {
	var list mserr.List
	for _, c := range cues {
		if c.End < c.Start {
			list.Add(mserr.New(mserr.NegativeDuration, "subtitle.cues",
				"cue at line %d ends before it starts (%d < %d)", c.StartLine, c.End, c.Start).
				WithLine(c.StartLine).
				WithTick(c.Start))
		}
	}
	list.Add(checkCues(cues))
	return list.Err()
}

// isBlank reports whether a line contains only spaces or a BOM.
func isBlank(s string) bool {
	s = strings.TrimPrefix(s, "\ufeff")
	return strings.TrimSpace(s) == ""
}

// stripBOM removes a leading UTF-8 BOM from the first line only.
func stripBOM(lines []line) {
	if len(lines) > 0 {
		lines[0].text = strings.TrimPrefix(lines[0].text, "\ufeff")
	}
}
