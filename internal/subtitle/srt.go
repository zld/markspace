package subtitle

import (
	"io"
	"strconv"
	"strings"

	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

// ParseSRT parses SubRip input into canonical ticks.
//
// Accepted shape per cue: an optional numeric label line, a timing line
// "HH:MM:SS,mmm --> HH:MM:SS,mmm" (a '.' decimal separator is also accepted
// in the wild and allowed here), one or more text lines, blank separator.
// Malformed timing lines, negative durations and overlaps produce structured
// errors with source line numbers; other cues are still parsed and returned
// so the caller can report all problems at once.
func ParseSRT(tb clock.Timebase, r io.Reader, lim Limits) ([]Cue, error) {
	lines, readErr := readLines(r, lim)
	stripBOM(lines)
	cues, err := parseSRTLines(tb, lines, lim)
	list := &mserr.List{}
	list.Add(readErr)
	list.Add(err)
	cues = sortCues(cues)
	list.Add(finalize(cues))
	return cues, list.Err()
}

func parseSRTLines(tb clock.Timebase, lines []line, lim Limits) ([]Cue, error) {
	var cues []Cue
	var list mserr.List
	i := 0
	for i < len(lines) {
		if isBlank(lines[i].text) {
			i++
			continue
		}
		startLine := lines[i]
		// Optional numeric label.
		if _, err := strconv.Atoi(strings.TrimSpace(startLine.text)); err == nil {
			i++
			if i >= len(lines) {
				list.Add(mserr.New(mserr.InvalidTime, "srt.parse", "cue label without timing line").WithLine(startLine.no))
				break
			}
		}
		timing := lines[i]
		start, end, perr := parseSRTTiming(tb, timing.text, timing.no)
		i++
		if perr != nil {
			list.Add(perr)
			// Skip the payload of the malformed cue up to the next blank.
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
		if len(payload) == 0 {
			list.Add(mserr.New(mserr.InvalidRange, "srt.parse", "cue has no text").WithLine(timing.no))
		}
		cues = append(cues, Cue{
			Start:     start,
			End:       end,
			Text:      strings.Join(payload, "\n"),
			StartLine: timing.no,
			EndLine:   timing.no,
		})
		if lim.MaxCues > 0 && len(cues) > lim.MaxCues {
			list.Add(mserr.New(mserr.OutOfBounds, "srt.parse", "more than %d cues", lim.MaxCues).WithLine(timing.no))
			break
		}
	}
	return cues, list.Err()
}

// parseSRTTiming parses "HH:MM:SS,mmm --> HH:MM:SS,mmm". Extra settings after
// the end timestamp (some SRT dialects append position data) are rejected
// because silently accepting them hides corrupt files.
func parseSRTTiming(tb clock.Timebase, s string, lineNo int) (int64, int64, error) {
	parts := strings.Split(s, "-->")
	if len(parts) != 2 {
		return 0, 0, mserr.New(mserr.InvalidTime, "srt.timing", "expected '-->' separator in %q", s).WithLine(lineNo)
	}
	startS := strings.TrimSpace(parts[0])
	endS := strings.TrimSpace(parts[1])
	start, err := parseSRTStamp(tb, startS, lineNo)
	if err != nil {
		return 0, 0, err
	}
	end, err := parseSRTStamp(tb, endS, lineNo)
	if err != nil {
		return 0, 0, err
	}
	if end < start {
		return 0, 0, mserr.New(mserr.NegativeDuration, "srt.timing",
			"cue ends before it starts (%d < %d)", end, start).WithLine(lineNo).WithTick(start)
	}
	return start, end, nil
}

func parseSRTStamp(tb clock.Timebase, s string, lineNo int) (int64, error) {
	// HH:MM:SS,mmm
	if len(s) != 12 {
		return 0, mserr.New(mserr.InvalidTime, "srt.timestamp", "timestamp %q must be HH:MM:SS,mmm", s).WithLine(lineNo)
	}
	if s[2] != ':' || s[5] != ':' {
		return 0, mserr.New(mserr.InvalidTime, "srt.timestamp", "timestamp %q must be HH:MM:SS,mmm", s).WithLine(lineNo)
	}
	if s[8] != ',' && s[8] != '.' {
		return 0, mserr.New(mserr.InvalidTime, "srt.timestamp", "timestamp %q needs ',' before milliseconds", s).WithLine(lineNo)
	}
	hh, err1 := atoiDigits(s[0:2])
	mm, err2 := atoiDigits(s[3:5])
	ss, err3 := atoiDigits(s[6:8])
	ms, err4 := atoiDigits(s[9:12])
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return 0, mserr.New(mserr.InvalidTime, "srt.timestamp", "non-numeric field in %q", s).WithLine(lineNo)
	}
	return timestamp(tb, hh, mm, ss, ms, lineNo, true, s)
}

// atoiDigits parses a fixed-width run of ASCII digits, rejecting empty or
// signed input.
func atoiDigits(s string) (int, error) {
	if s == "" {
		return 0, strconv.ErrSyntax
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, strconv.ErrSyntax
		}
	}
	return strconv.Atoi(s)
}
