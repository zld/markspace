package manifest

import (
	"bufio"
	"os"
	"strconv"
	"strings"

	"archive-lab/internal/media"
)

// buildOffsetLineIndex returns a function mapping a byte offset to a
// 1-based line number. The index holds newline offsets only, so it stays
// small even for large manifests.
func buildOffsetLineIndex(data []byte) func(int64) int {
	offsets := []int64{0}
	for i, b := range data {
		if b == '\n' {
			offsets = append(offsets, int64(i+1))
		}
	}
	return func(off int64) int {
		lo, hi := 0, len(offsets)-1
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if offsets[mid] <= off {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		return lo + 1
	}
}

// findAttrLine scans the current manifest for the first line containing
// needle and returns its 1-based line number. Unknown positions fall back to
// line 1 so an error is never returned without a location.
func findAttrLine(needle string) int {
	path := currentScanPath
	if path == "" {
		return 1
	}
	f, err := os.Open(path)
	if err != nil {
		return 1
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	line := 0
	for sc.Scan() {
		line++
		if strings.Contains(sc.Text(), needle) {
			return line
		}
	}
	return 1
}

// currentScanPath is set by ParseDASH so attribute lookups know which file
// to scan. Parsing is single-goroutine per call.
var currentScanPath string

// expandTemplate resolves the DASH $...$ identifiers we support. Any other
// identifier is rejected because silently producing a literal "$X$" file
// name would hide unsupported features.
func expandTemplate(tpl, repID string, number uint64, time int64) (string, error) {
	var b strings.Builder
	for {
		i := strings.IndexByte(tpl, '$')
		if i < 0 {
			b.WriteString(tpl)
			break
		}
		b.WriteString(tpl[:i])
		tpl = tpl[i+1:]
		j := strings.IndexByte(tpl, '$')
		if j < 0 {
			return "", media.Locate("dash", media.Location{},
				media.ErrInvalidDuration, "unclosed $ in template: "+tpl)
		}
		token, format := tpl[:j], ""
		tpl = tpl[j+1:]
		if k := strings.IndexByte(token, '%'); k >= 0 {
			token, format = token[:k], token[k:]
		}
		switch token {
		case "RepresentationID":
			b.WriteString(repID)
		case "Number":
			if format != "" {
				b.WriteString(formatUnsigned(format, number))
			} else {
				b.WriteString(strconv.FormatUint(number, 10))
			}
		case "Time":
			b.WriteString(strconv.FormatInt(time, 10))
		case "":
			b.WriteByte('$') // escaped $$
		default:
			return "", media.Locate("dash", media.Location{},
				media.ErrInvalidDuration, "unsupported template identifier: $"+token+"$")
		}
	}
	return b.String(), nil
}

func formatUnsigned(format string, v uint64) string {
	width := 0
	// Supported form: %0Nd (width only).
	s := strings.TrimPrefix(format, "%")
	s = strings.TrimSuffix(s, "d")
	s = strings.TrimLeft(s, "0")
	if s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			width = n
		}
	}
	out := strconv.FormatUint(v, 10)
	if width > len(out) {
		return strings.Repeat("0", width-len(out)) + out
	}
	return out
}

// parseXSDurationNanos parses a subset of xs:duration: PnDTnHnMnS with an
// optional fractional-second part. Months/years are rejected as ambiguous
// without a fixed calendar, matching the local-archive scope.
func parseXSDurationNanos(s string) (int64, error) {
	if s == "" || s[0] != 'P' {
		return 0, media.ErrInvalidDuration
	}
	body := s[1:]
	datePart, timePart := body, ""
	if i := strings.IndexByte(body, 'T'); i >= 0 {
		datePart, timePart = body[:i], body[i+1:]
	}
	var total int64
	consume := func(part string, unit byte, scale int64) (string, error) {
		for {
			i := strings.IndexByte(part, unit)
			if i < 0 {
				return part, nil
			}
			n, err := strconv.ParseInt(part[:i], 10, 64)
			if err != nil || n < 0 {
				return "", media.ErrInvalidDuration
			}
			v, err := mulInt(n, scale)
			if err != nil {
				return "", err
			}
			total, err = addInt(total, v)
			if err != nil {
				return "", err
			}
			part = part[i+1:]
		}
	}
	rest, err := consume(datePart, 'D', media.NanoPerSecond*86400)
	if err != nil {
		return 0, err
	}
	if rest != "" { // unconsumed date components (W/M/Y) are unsupported
		return 0, media.ErrInvalidDuration
	}
	rest, err = consume(timePart, 'H', media.NanoPerSecond*3600)
	if err != nil {
		return 0, err
	}
	rest, err = consume(rest, 'M', media.NanoPerSecond*60)
	if err != nil {
		return 0, err
	}
	if rest != "" {
		if !strings.HasSuffix(rest, "S") {
			return 0, media.ErrInvalidDuration
		}
		num, frac := rest[:len(rest)-1], ""
		if k := strings.IndexByte(num, '.'); k >= 0 {
			num, frac = num[:k], num[k+1:]
		}
		n, err := strconv.ParseInt(num, 10, 64)
		if err != nil || n < 0 {
			return 0, media.ErrInvalidDuration
		}
		total, err = addInt(total, n*media.NanoPerSecond)
		if err != nil {
			return 0, err
		}
		if frac != "" {
			if len(frac) > 9 {
				return 0, media.ErrInvalidDuration
			}
			f, err := strconv.ParseInt(frac, 10, 64)
			if err != nil {
				return 0, media.ErrInvalidDuration
			}
			for i := len(frac); i < 9; i++ {
				f *= 10
			}
			total, err = addInt(total, f)
			if err != nil {
				return 0, err
			}
		}
	}
	if total <= 0 {
		return 0, media.ErrInvalidDuration
	}
	return total, nil
}

func mulInt(a, b int64) (int64, error) {
	if a != 0 && (a*b)/a != b {
		return 0, media.ErrOverflow
	}
	return a * b, nil
}

func addInt(a, b int64) (int64, error) {
	r := a + b
	if (b > 0 && r < a) || (b < 0 && r > a) {
		return 0, media.ErrOverflow
	}
	return r, nil
}
