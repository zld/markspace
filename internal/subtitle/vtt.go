package subtitle

import (
	"fmt"
	"strings"

	"archivectl/internal/clock"
)

// ParseVTT scans a WebVTT buffer. Cue identifiers, cue settings, NOTE/
// STYLE/REGION blocks and multi-line payloads are supported. Unparseable
// blocks are reported with byte offsets and skipped so scanning continues.
func ParseVTT(data []byte) Result {
	res := Result{Format: VTT, Bytes: int64(len(data)), Complete: true}
	lines := splitLines(data)
	if len(lines) > 0 {
		lines[0].text = stripBOM(lines[0].text)
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[0].text, "WEBVTT") {
		res.addIssue(Issue{
			Code:        clock.CodeSubtitle,
			Offset:      0,
			Line:        1,
			Detail:      "missing WEBVTT signature",
			Recoverable: false,
		})
	} else {
		res.Header = lines[0].text
	}

	i := 0
	// Skip header and its metadata up to the first blank line.
	if len(lines) > 0 && strings.HasPrefix(lines[0].text, "WEBVTT") {
		i = 1
		for i < len(lines) && !isBlank(lines[i].text) {
			i++
		}
	}

	for i < len(lines) {
		if isBlank(lines[i].text) {
			i++
			continue
		}
		blockStart := i
		lineText := lines[i].text

		// NOTE, STYLE and REGION blocks run to the next blank line.
		if strings.HasPrefix(lineText, "NOTE") && (len(lineText) == 4 || lineText[4] == ' ' || lineText[4] == '\t') ||
			strings.HasPrefix(lineText, "STYLE") || strings.HasPrefix(lineText, "REGION") {
			i = skipToBlank(lines, i+1)
			continue
		}

		id := ""
		j := i
		if !strings.Contains(lineText, "-->") {
			// Treat as cue identifier only when the next line is timing.
			if j+1 < len(lines) && strings.Contains(lines[j+1].text, "-->") {
				id = lineText
				j++
			} else {
				res.addIssue(Issue{
					Code:        clock.CodeSubtitle,
					Offset:      lines[j].offset,
					Line:        lines[j].line,
					Detail:      fmt.Sprintf("expected cue timing, got %q", truncateForLine(lineText)),
					Recoverable: true,
				})
				i = skipToBlank(lines, j+1)
				continue
			}
		}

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
		startNs, err := ParseVTTTimestamp(startS, timing.offset, timing.line)
		if err != nil {
			res.addClockIssue(err)
			i = skipToBlank(lines, j+1)
			continue
		}
		endNs, err := ParseVTTTimestamp(endS, timing.offset, timing.line)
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

		blockOffset := lines[blockStart].offset
		blockLine := lines[blockStart].line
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
			ID:        id,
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

// DetectFormat sniffs the subtitle format from the buffer signature.
func DetectFormat(data []byte) Format {
	trimmed := strings.TrimPrefix(string(data), "\uFEFF")
	trimmed = strings.TrimLeft(trimmed, " \t\r\n")
	if strings.HasPrefix(trimmed, "WEBVTT") {
		return VTT
	}
	return SRT
}

// Parse dispatches on an explicit format, or sniffs when format is empty.
func Parse(data []byte, format Format) Result {
	switch format {
	case VTT:
		return ParseVTT(data)
	case SRT:
		return ParseSRT(data)
	}
	return Parse(data, DetectFormat(data))
}
