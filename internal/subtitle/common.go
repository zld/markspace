package subtitle

import (
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"archivectl/internal/clock"
)

// Format identifies a supported subtitle container.
type Format string

const (
	SRT Format = "srt"
	VTT Format = "vtt"
)

// Cue is one parsed subtitle cue. Times are absolute nanoseconds on the
// shared clock; byte offsets refer to the original source buffer.
type Cue struct {
	Index     int      // 1-based cue ordinal in file order
	ID        string   // VTT identifier, or SRT sequence label
	Start     int64    // nanoseconds
	End       int64    // nanoseconds
	Text      []string // payload lines, raw
	Settings  string   // VTT settings or SRT position metadata, raw
	TimingRaw string   // original timing line
	Offset    int64    // byte offset of the cue block
	Line      int      // 1-based line number of the cue block
	SpanEnd   int64    // byte offset just past the cue block
	LineEnd   int      // 1-based line number of the last payload line
	Truncated bool     // cue ran to EOF without a terminating blank line
}

// TextJoined joins payload lines with newlines.
func (c Cue) TextJoined() string { return strings.Join(c.Text, "\n") }

// Issue records an unrecoverable or degraded item found while scanning.
type Issue struct {
	Code        string
	Offset      int64
	Line        int
	Detail      string
	CueIndex    int
	Recoverable bool
}

// String renders a stable one-line representation for reports.
func (i Issue) String() string {
	return fmt.Sprintf("%s offset=%d line=%d recoverable=%v %s",
		i.Code, i.Offset, i.Line, i.Recoverable, i.Detail)
}

// Result is the outcome of scanning one subtitle file.
type Result struct {
	Format   Format
	Header   string
	Cues     []Cue
	Issues   []Issue
	Bytes    int64
	Complete bool // false when scanning could not reach a clean EOF
}

// sourceLine is one physical line with its byte offset and line number.
type sourceLine struct {
	text   string
	offset int64
	line   int
}

// splitLines splits raw bytes into lines, accepting LF, CRLF and lone CR.
// Offsets point at the first byte of the line. A trailing newline does not
// produce an extra empty line.
func splitLines(data []byte) []sourceLine {
	lines := make([]sourceLine, 0, bytes.Count(data, []byte{'\n'})+1)
	start := 0
	lineNo := 1
	for i := 0; i < len(data); i++ {
		if data[i] != '\n' && data[i] != '\r' {
			continue
		}
		end := i
		if data[i] == '\r' && i+1 < len(data) && data[i+1] == '\n' {
			i++
		}
		lines = append(lines, sourceLine{text: string(data[start:end]), offset: int64(start), line: lineNo})
		lineNo++
		start = i + 1
	}
	if start < len(data) {
		lines = append(lines, sourceLine{text: string(data[start:]), offset: int64(start), line: lineNo})
	}
	return lines
}

// stripBOM removes a leading UTF-8 byte-order mark.
func stripBOM(s string) string {
	return strings.TrimPrefix(s, "\uFEFF")
}

func isBlank(s string) bool { return strings.TrimSpace(s) == "" }

// splitTimingLine separates "start --> end [settings]" into its parts.
func splitTimingLine(s string) (start, end, settings string, ok bool) {
	idx := strings.Index(s, "-->")
	if idx < 0 {
		return "", "", "", false
	}
	start = strings.TrimSpace(s[:idx])
	rest := strings.TrimSpace(s[idx+3:])
	if rest == "" {
		return "", "", "", false
	}
	end = rest
	settings = ""
	if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
		end = strings.TrimSpace(rest[:sp])
		settings = strings.TrimSpace(rest[sp+1:])
	}
	if start == "" || end == "" {
		return "", "", "", false
	}
	return start, end, settings, true
}

// parseClockFields converts colon-separated h:m:s and an optional
// millisecond field into nanoseconds, guarding every range explicitly.
func parseClockFields(parts []string, millis int64, offset int64, line int) (int64, error) {
	if len(parts) < 2 {
		return 0, clock.At(clock.CodeBadTimecode, clock.ErrBadTimecode, offset, line, "not enough time fields")
	}
	var nums []int64
	for _, p := range parts {
		if p == "" {
			return 0, clock.At(clock.CodeBadTimecode, clock.ErrBadTimecode, offset, line, "empty time field")
		}
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 {
			return 0, clock.At(clock.CodeBadTimecode, clock.ErrBadTimecode, offset, line,
				fmt.Sprintf("non-numeric time field %q", p))
		}
		nums = append(nums, n)
	}
	var h, m, s int64
	switch len(nums) {
	case 3:
		h, m, s = nums[0], nums[1], nums[2]
	case 2: // MM:SS
		m, s = nums[0], nums[1]
	default:
		return 0, clock.At(clock.CodeBadTimecode, clock.ErrBadTimecode, offset, line, "unsupported time shape")
	}
	if m >= 60 || s >= 60 {
		return 0, clock.At(clock.CodeFieldRange, clock.ErrFieldRange, offset, line,
			fmt.Sprintf("minute/second out of range: %02d:%02d", m, s))
	}
	ns, err := clock.FromComponents(h, m, s, millis)
	if err != nil {
		return 0, clock.Wrap(clock.CodeOf(err), err)
	}
	return ns, nil
}

// splitFraction splits "SS,mmm"/"SS.mmm" into seconds and milliseconds.
func splitFraction(s string, offset int64, line int) (string, int64, error) {
	sep := strings.LastIndexAny(s, ".,")
	if sep < 0 {
		return "", 0, clock.At(clock.CodeBadTimecode, clock.ErrBadTimecode, offset, line,
			"missing millisecond separator")
	}
	frac := s[sep+1:]
	if len(frac) != 3 {
		return "", 0, clock.At(clock.CodeBadTimecode, clock.ErrBadTimecode, offset, line,
			fmt.Sprintf("milliseconds must be 3 digits, got %q", frac))
	}
	ms, err := strconv.ParseInt(frac, 10, 64)
	if err != nil || ms < 0 || ms > 999 {
		return "", 0, clock.At(clock.CodeBadTimecode, clock.ErrBadTimecode, offset, line,
			fmt.Sprintf("invalid milliseconds %q", frac))
	}
	return s[:sep], ms, nil
}

// ParseSRTTimestamp parses "HH:MM:SS,mmm" or "HH:MM:SS.mmm".
func ParseSRTTimestamp(s string, offset int64, line int) (int64, error) {
	body, ms, err := splitFraction(strings.TrimSpace(s), offset, line)
	if err != nil {
		return 0, err
	}
	parts := strings.Split(body, ":")
	if len(parts) != 3 {
		return 0, clock.At(clock.CodeBadTimecode, clock.ErrBadTimecode, offset, line,
			fmt.Sprintf("SRT timestamp needs HH:MM:SS, got %q", s))
	}
	return parseClockFields(parts, ms, offset, line)
}

// ParseVTTTimestamp parses "MM:SS.mmm" or "HH:MM:SS.mmm".
func ParseVTTTimestamp(s string, offset int64, line int) (int64, error) {
	body, ms, err := splitFraction(strings.TrimSpace(s), offset, line)
	if err != nil {
		return 0, err
	}
	parts := strings.Split(body, ":")
	if len(parts) != 2 && len(parts) != 3 {
		return 0, clock.At(clock.CodeBadTimecode, clock.ErrBadTimecode, offset, line,
			fmt.Sprintf("WebVTT timestamp needs [HH:]MM:SS, got %q", s))
	}
	return parseClockFields(parts, ms, offset, line)
}

// SortIssues orders issues by source position and code for stable reports.
func SortIssues(issues []Issue) {
	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].Offset != issues[j].Offset {
			return issues[i].Offset < issues[j].Offset
		}
		return issues[i].Code < issues[j].Code
	})
}

// CheckBounds verifies cue times against a media duration. An empty
// duration skips end checks but still rejects cues that begin past it.
func CheckBounds(cues []Cue, duration int64) []Issue {
	if duration <= 0 {
		return nil
	}
	var issues []Issue
	for _, c := range cues {
		if c.Start >= duration || c.End > duration {
			issues = append(issues, Issue{
				Code:        clock.CodeCueOutOfRange,
				Offset:      c.Offset,
				Line:        c.Line,
				Detail:      fmt.Sprintf("cue %d [%d,%d] ns exceeds media duration %d ns", c.Index, c.Start, c.End, duration),
				CueIndex:    c.Index,
				Recoverable: true,
			})
		}
	}
	return issues
}

// IssuesToReport flattens issues from several files with a source label.
func IssuesToReport(source string, issues []Issue) []string {
	out := make([]string, 0, len(issues))
	for _, is := range issues {
		out = append(out, fmt.Sprintf("%s %s", source, is.String()))
	}
	return out
}
