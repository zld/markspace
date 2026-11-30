package subtitle

import (
	"io"
	"sort"
	"strings"

	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

// ParseVTT parses WebVTT input into canonical ticks.
//
// Supported: the mandatory "WEBVTT" signature (with optional trailing
// header text), NOTE/STYLE/REGION blocks, a cue identifier line, and cue
// timings "HH:MM:SS.mmm" or "MM:SS.mmm" with an optional end timestamp
// (missing end means the cue is malformed here because delivery requires an
// explicit end). Cue settings after the end timestamp are accepted and
// ignored, as the WebVTT grammar allows them. Cue text is preserved verbatim
// after normalising the line endings.
//
// As with SRT, every malformed cue yields a structured error with a source
// line number and the remaining cues are still returned.
func ParseVTT(tb clock.Timebase, r io.Reader, lim Limits) ([]Cue, error) {
	lines, readErr := readLines(r, lim)
	stripBOM(lines)
	// The first non-blank line must be the signature.
	var list mserr.List
	list.Add(readErr)
	start := 0
	for start < len(lines) && isBlank(lines[start].text) {
		start++
	}
	if start >= len(lines) || !strings.HasPrefix(lines[start].text, "WEBVTT") {
		list.Add(mserr.New(mserr.InvalidBox, "vtt.parse", "missing WEBVTT signature").WithLine(start + 1))
		return nil, list.Err()
	}
	// Reject a signature that is not exactly "WEBVTT" followed by space/tab.
	if sig := lines[start].text; len(sig) > 6 && sig[6] != ' ' && sig[6] != '\t' {
		list.Add(mserr.New(mserr.InvalidBox, "vtt.parse", "malformed WEBVTT signature").WithLine(lines[start].no))
		return nil, list.Err()
	}
	cues, err := parseVTTBlocks(tb, lines[start+1:], lim)
	list.Add(err)
	cues = sortCues(cues)
	list.Add(finalize(cues))
	return cues, list.Err()
}

func parseVTTBlocks(tb clock.Timebase, lines []line, lim Limits) ([]Cue, error) {
	var cues []Cue
	var list mserr.List
	i := 0
	for i < len(lines) {
		if isBlank(lines[i].text) {
			i++
			continue
		}
		// Structural blocks: NOTE, STYLE, REGION.
		head := strings.TrimSpace(lines[i].text)
		if strings.HasPrefix(head, "NOTE") && (len(head) == 4 || head[4] == ' ' || head[4] == '\t') {
			for i < len(lines) && !isBlank(lines[i].text) {
				i++
			}
			continue
		}
		if head == "STYLE" || head == "REGION" {
			// A one-line form is allowed.
			i++
			for i < len(lines) && !isBlank(lines[i].text) {
				i++
			}
			continue
		}
		// Optional identifier line: the next non-blank line is either a
		// timing line or (if this line is not timing) this is the id.
		timingIdx := i
		if !looksLikeVTTTiming(lines[i].text) {
			timingIdx = i + 1
			for timingIdx < len(lines) && isBlank(lines[timingIdx].text) {
				timingIdx++
			}
			if timingIdx >= len(lines) || !looksLikeVTTTiming(lines[timingIdx].text) {
				list.Add(mserr.New(mserr.InvalidTime, "vtt.parse", "cue is missing a timing line").WithLine(lines[i].no))
				// Skip the whole malformed block.
				for i < len(lines) && !isBlank(lines[i].text) {
					i++
				}
				continue
			}
		}
		timingLine := lines[timingIdx]
		start, end, perr := parseVTTTiming(tb, timingLine.text, timingLine.no)
		i = timingIdx + 1
		if perr != nil {
			list.Add(perr)
			for i < len(lines) && !isBlank(lines[i].text) {
				i++
			}
			continue
		}
		var payload []string
		for i < len(lines) && !isBlank(lines[i].text) {
			payload = append(payload, lines[i].text)
			i++
		}
		cues = append(cues, Cue{
			Start:     start,
			End:       end,
			Text:      strings.Join(payload, "\n"),
			StartLine: timingLine.no,
			EndLine:   timingLine.no,
		})
		if lim.MaxCues > 0 && len(cues) > lim.MaxCues {
			list.Add(mserr.New(mserr.OutOfBounds, "vtt.parse", "more than %d cues", lim.MaxCues).WithLine(timingLine.no))
			break
		}
	}
	return cues, list.Err()
}

func looksLikeVTTTiming(s string) bool {
	return strings.Contains(s, "-->")
}

// parseVTTTiming parses "start --> end [settings]".
func parseVTTTiming(tb clock.Timebase, s string, lineNo int) (int64, int64, error) {
	parts := strings.SplitN(s, "-->", 2)
	if len(parts) != 2 {
		return 0, 0, mserr.New(mserr.InvalidTime, "vtt.timing", "expected '-->' separator in %q", s).WithLine(lineNo)
	}
	startS := strings.TrimSpace(parts[0])
	rest := strings.TrimSpace(parts[1])
	// The end timestamp is the first whitespace-delimited token.
	endS := rest
	if idx := strings.IndexAny(rest, " \t"); idx >= 0 {
		endS = strings.TrimSpace(rest[:idx])
	}
	start, err := parseVTTStamp(tb, startS, lineNo)
	if err != nil {
		return 0, 0, err
	}
	end, err := parseVTTStamp(tb, endS, lineNo)
	if err != nil {
		return 0, 0, err
	}
	if end < start {
		return 0, 0, mserr.New(mserr.NegativeDuration, "vtt.timing",
			"cue ends before it starts (%d < %d)", end, start).WithLine(lineNo).WithTick(start)
	}
	return start, end, nil
}

func parseVTTStamp(tb clock.Timebase, s string, lineNo int) (int64, error) {
	// Either HH:MM:SS.mmm or MM:SS.mmm.
	var ms int
	var err error
	dot := strings.LastIndexByte(s, '.')
	if dot < 0 {
		return 0, mserr.New(mserr.InvalidTime, "vtt.timestamp", "timestamp %q needs a fractional part", s).WithLine(lineNo)
	}
	frac := s[dot+1:]
	if len(frac) != 3 {
		return 0, mserr.New(mserr.InvalidTime, "vtt.timestamp", "timestamp %q must have exactly 3 fractional digits", s).WithLine(lineNo)
	}
	ms, err = atoiDigits(frac)
	if err != nil {
		return 0, mserr.New(mserr.InvalidTime, "vtt.timestamp", "non-numeric milliseconds in %q", s).WithLine(lineNo)
	}
	whole := s[:dot]
	fields := strings.Split(whole, ":")
	var hh, mm, ss int
	switch len(fields) {
	case 3:
		hh, err = atoiDigits(fields[0])
		if err == nil {
			mm, err = atoiDigits(fields[1])
		}
		if err == nil {
			ss, err = atoiDigits(fields[2])
		}
	case 2:
		mm, err = atoiDigits(fields[0])
		if err == nil {
			ss, err = atoiDigits(fields[1])
		}
	default:
		return 0, mserr.New(mserr.InvalidTime, "vtt.timestamp", "timestamp %q must be HH:MM:SS.mmm or MM:SS.mmm", s).WithLine(lineNo)
	}
	if err != nil {
		return 0, mserr.New(mserr.InvalidTime, "vtt.timestamp", "non-numeric field in %q", s).WithLine(lineNo)
	}
	return timestamp(tb, hh, mm, ss, ms, lineNo, false, s)
}

// sortCues returns a stable copy ordered by start tick then source line, so
// downstream alignment is deterministic regardless of file order. Cues with
// equal starts keep their source order.
func sortCues(cues []Cue) []Cue {
	out := append([]Cue(nil), cues...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		return out[i].StartLine < out[j].StartLine
	})
	for i := range out {
		out[i].Index = i + 1
	}
	return out
}
