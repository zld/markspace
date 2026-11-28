package subtitle

import (
	"fmt"
	"strings"

	"archivectl/internal/clock"
)

// ParseSRT scans a SubRip buffer. Multi-line cues are preserved verbatim;
// malformed timing lines and truncated cues are reported with their byte
// offsets and skipped so that scanning continues with the next block.
func ParseSRT(data []byte) Result {
	res := Result{Format: SRT, Bytes: int64(len(data)), Complete: true}
	lines := splitLines(data)
	if len(lines) > 0 {
		lines[0].text = stripBOM(lines[0].text)
	}
	i := 0
	for i < len(lines) {
		if isBlank(lines[i].text) {
			i++
			continue
		}
		// Optional numeric sequence line.
		seqLine := -1
		seq := ""
		j := i
		if !strings.Contains(lines[j].text, "-->") {
			if j+1 < len(lines) && strings.Contains(lines[j+1].text, "-->") {
				seq = strings.TrimSpace(lines[j].text)
				seqLine = j
				j++
			} else {
				res.addIssue(Issue{
					Code:        clock.CodeSubtitle,
					Offset:      lines[j].offset,
					Line:        lines[j].line,
					Detail:      fmt.Sprintf("expected timing line, got %q", truncateForLine(lines[j].text)),
					Recoverable: true,
				})
				i = j + 1
				continue
			}
		}
		_ = seqLine

		timing := lines[j]
		startS, endS, settings, ok := splitTimingLine(timing.text)
		if !ok {
			res.addIssue(Issue{
				Code:        clock.CodeBadTimecode,
				Offset:      timing.offset,
				Line:        timing.line,
				Detail:      fmt.Sprintf("invalid timing line %q", truncateForLine(timing.text)),
				Recoverable: false,
			})
			i = skipToBlank(lines, j+1)
			continue
		}
		startNs, err := ParseSRTTimestamp(startS, timing.offset, timing.line)
		if err != nil {
			res.addClockIssue(err)
			i = skipToBlank(lines, j+1)
			continue
		}
		endNs, err := ParseSRTTimestamp(endS, timing.offset, timing.line)
		if err != nil {
			res.addClockIssue(err)
			i = skipToBlank(lines, j+1)
			continue
		}

		k := j + 1
		var payload []string
		for k < len(lines) && !isBlank(lines[k].text) {
			payload = append(payload, lines[k].text)
			k++
		}

		blockOffset := lines[i].offset
		blockLine := lines[i].line
		truncated := k >= len(lines) && len(payload) == 0
		if truncated {
			res.addIssue(Issue{
				Code:        clock.CodeTruncated,
				Offset:      blockOffset,
				Line:        blockLine,
				Detail:      "cue reaches end of file without a terminating blank line",
				Recoverable: false,
			})
			res.Complete = false
			i = k
			continue
		}
		if endNs < startNs {
			res.addIssue(Issue{
				Code:        clock.CodeCueRange,
				Offset:      timing.offset,
				Line:        timing.line,
				Detail:      fmt.Sprintf("cue end %d ns precedes start %d ns", endNs, startNs),
				Recoverable: false,
			})
			res.Complete = false
			i = k + 1
			continue
		}

		spanEnd := int64(len(data))
		lineEnd := timing.line
		if k < len(lines) {
			spanEnd = lines[k].offset
			if k > 0 {
				lineEnd = lines[k-1].line
			}
		} else if len(lines) > 0 {
			lineEnd = lines[len(lines)-1].line
		}

		res.Cues = append(res.Cues, Cue{
			Index:     len(res.Cues) + 1,
			ID:        seq,
			Start:     startNs,
			End:       endNs,
			Text:      payload,
			Settings:  settings,
			TimingRaw: timing.text,
			Offset:    blockOffset,
			Line:      blockLine,
			SpanEnd:   spanEnd,
			LineEnd:   lineEnd,
		})
		i = k + 1
	}
	SortIssues(res.Issues)
	return res
}

// addIssue appends an issue and clears the Complete flag for hard failures.
func (r *Result) addIssue(is Issue) {
	if !is.Recoverable {
		r.Complete = false
	}
	r.Issues = append(r.Issues, is)
}

// addClockIssue converts a clock error into a subtitle issue preserving code,
// offset and line.
func (r *Result) addClockIssue(err error) {
	r.addIssue(Issue{
		Code:        clock.CodeOf(err),
		Offset:      clock.OffsetOf(err),
		Line:        clock.LineOf(err),
		Detail:      err.Error(),
		Recoverable: false,
	})
}

// skipToBlank returns the index of the first blank line at or after i, or
// len(lines) when none exists.
func skipToBlank(lines []sourceLine, i int) int {
	for i < len(lines) && !isBlank(lines[i].text) {
		i++
	}
	if i < len(lines) {
		return i + 1
	}
	return i
}

func truncateForLine(s string) string {
	if len(s) <= 40 {
		return s
	}
	return s[:40] + "..."
}
