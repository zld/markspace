package manifest

import (
	"strconv"
	"strings"

	"archive-lab/internal/media"
)

func splitTag(line string) (tag, value string) {
	if i := strings.IndexByte(line, ':'); i >= 0 {
		return line[:i], line[i+1:]
	}
	return line, ""
}

// tagAttr extracts a quoted or bare attribute value. Only the attributes
// needed locally are supported; unknown attributes are ignored.
func tagAttr(attrs, name string) string {
	prefix := name + "="
	for {
		idx := strings.Index(attrs, prefix)
		if idx < 0 {
			return ""
		}
		if idx > 0 {
			prev := attrs[idx-1]
			if prev != ',' && prev != ' ' {
				attrs = attrs[idx+1:]
				continue
			}
		}
		v := attrs[idx+len(prefix):]
		if strings.HasPrefix(v, "\"") {
			end := strings.IndexByte(v[1:], '"')
			if end < 0 {
				return ""
			}
			return v[1 : 1+end]
		}
		if end := strings.IndexAny(v, ","); end >= 0 {
			return v[:end]
		}
		return v
	}
}

func parsePositiveInt(value string, loc media.Location) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || n < 0 {
		return 0, media.Locate("hls", loc, media.ErrInvalidDuration, "expected non-negative integer: "+value)
	}
	return n, nil
}

func dedupRefs(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, r := range in {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}
