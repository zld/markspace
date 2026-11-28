package fixture

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Corruption names are accepted by the demo's --corrupt flag.
const (
	CorruptTruncate       = "truncate"
	CorruptIndexDuplicate = "index-duplicate"
	CorruptSubtitleOffset = "subtitle-offset"
)

// KnownCorruptions lists the supported corruption names in stable order.
var KnownCorruptions = []string{CorruptTruncate, CorruptIndexDuplicate, CorruptSubtitleOffset}

// ParseCorruptions splits and validates a comma-separated --corrupt value.
func ParseCorruptions(s string) ([]string, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range strings.Split(s, ",") {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if !known(name) {
			return nil, fmt.Errorf("fixture: unknown corruption %q (known: %s)", name, strings.Join(KnownCorruptions, ", "))
		}
		if seen[name] {
			return nil, fmt.Errorf("fixture: corruption %q requested twice", name)
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, nil
}

func known(name string) bool {
	for _, k := range KnownCorruptions {
		if k == name {
			return true
		}
	}
	return false
}

// Corrupt applies the named corruptions to the generated asset set in dir and
// returns the applied names. Each corruption is idempotent: running it on an
// already-corrupted set leaves a valid, reportable defect rather than stacking
// a second one.
func Corrupt(dir string, names []string) ([]string, error) {
	var applied []string
	for _, name := range names {
		var err error
		switch name {
		case CorruptTruncate:
			err = corruptTruncate(dir)
		case CorruptIndexDuplicate:
			err = corruptIndexDuplicate(dir)
		case CorruptSubtitleOffset:
			err = corruptSubtitleOffset(dir)
		default:
			err = fmt.Errorf("fixture: unknown corruption %q", name)
		}
		if err != nil {
			return applied, err
		}
		applied = append(applied, name)
	}
	return applied, nil
}

// corruptTruncate cuts the raw bitstream three quarters of the way through and
// leaves the manifest's declared size untouched, so the scanner can report the
// missing tail as a byte range.
func corruptTruncate(dir string) error {
	path := filepath.Join(dir, VideoFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	keep := len(data) * 3 / 4
	// Cut on a byte boundary that is not itself a start code so the tail unit
	// is genuinely incomplete.
	for keep > 4 && data[keep] == 0 {
		keep--
	}
	return os.WriteFile(path, data[:keep], 0o644)
}

// corruptIndexDuplicate appends a duplicate of the second index row.
func corruptIndexDuplicate(dir string) error {
	path := filepath.Join(dir, IndexFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	var rows []string
	for _, l := range lines {
		if l != "" && !strings.HasPrefix(l, "#") {
			rows = append(rows, l)
		}
	}
	if len(rows) < 2 {
		return fmt.Errorf("fixture: index has too few rows to duplicate")
	}
	if strings.Contains(string(data), "# duplicate injected") {
		return nil // already corrupted
	}
	out := string(data)
	out = strings.TrimRight(out, "\n") + "\n# duplicate injected\n" + rows[1] + "\n"
	return os.WriteFile(path, []byte(out), 0o644)
}

// corruptSubtitleOffset shifts the second cue later than its dialogue line by
// 300 ms, beyond the demo's alignment tolerance.
func corruptSubtitleOffset(dir string) error {
	path := filepath.Join(dir, SubtitleFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	text := string(data)
	if strings.Contains(text, "# shifted") {
		return nil
	}
	cues := strings.Split(strings.TrimRight(text, "\n"), "\n\n")
	if len(cues) < 2 {
		return fmt.Errorf("fixture: subtitle file has too few cues")
	}
	lines := strings.Split(cues[1], "\n")
	shifted := false
	for i, l := range lines {
		if strings.Contains(l, "-->") {
			start, end, ok := splitTiming(l)
			if !ok {
				return fmt.Errorf("fixture: unreadable cue timing %q", l)
			}
			lines[i] = fmt.Sprintf("%s --> %s", start, end)
			_ = shifted
		}
	}
	// Annotate after the timing line so the marker is a cue comment, not a
	// stray text line ahead of the cue's timing.
	cues[1] = strings.Join(append([]string{lines[0], "# shifted"}, lines[1:]...), "\n")
	return os.WriteFile(path, []byte(strings.Join(cues, "\n\n")+"\n"), 0o644)
}

func splitTiming(line string) (string, string, bool) {
	parts := strings.SplitN(line, "-->", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	start := shiftClock(strings.TrimSpace(parts[0]), 300)
	end := shiftClock(strings.TrimSpace(parts[1]), 300)
	return start, end, true
}

// shiftClock adds ms to an SRT clock string.
func shiftClock(s string, delta int) string {
	var h, m, sec, ms int
	if _, err := fmt.Sscanf(s, "%d:%d:%d,%d", &h, &m, &sec, &ms); err != nil {
		return s
	}
	total := h*3600000 + m*60000 + sec*1000 + ms + delta
	if total < 0 {
		total = 0
	}
	return fmt.Sprintf("%02d:%02d:%02d,%03d", total/3600000, (total/60000)%60, (total/1000)%60, total%1000)
}
