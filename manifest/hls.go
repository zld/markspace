package manifest

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"mediasync/model"
)

// ParseHLS reads an HLS media playlist (.m3u8), resolves every segment
// reference against the playlist directory and validates durations.
func ParseHLS(path string) (*Playlist, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, model.NewError(model.CatMalformedManifest, path, err.Error())
	}
	dir := filepath.Dir(abs)
	f, err := os.Open(abs)
	if err != nil {
		return nil, model.NewError(model.CatMissingSegment, abs, "cannot open manifest: "+err.Error())
	}
	defer f.Close()

	pl := &Playlist{Kind: KindHLS, Source: abs, Dir: dir, Timescale: 1}
	scanner := bufio.NewScanner(f)
	lineNo := 0
	sawHeader := false
	var pendingDur int64
	haveDur := false
	idx := 0
	startNS := int64(0)

	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXT") {
			if line == "#EXTM3U" {
				sawHeader = true
				continue
			}
			if strings.HasPrefix(line, "#EXTINF:") {
				secs, perr := parseEXTINF(strings.TrimPrefix(line, "#EXTINF:"))
				if perr != nil {
					return nil, model.NewError(model.CatInvalidDuration, abs, perr.Error()).
						AtOffset(int64(lineNo))
				}
				pendingDur = secs
				haveDur = true
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue // other tags/comments
		}
		if !sawHeader {
			return nil, model.NewError(model.CatMalformedManifest, abs,
				"missing #EXTM3U header").AtOffset(int64(lineNo))
		}
		if !haveDur {
			return nil, model.NewError(model.CatInvalidDuration, abs,
				"segment without preceding #EXTINF duration").AtOffset(int64(lineNo))
		}
		fp, rerr := resolvePath(dir, line, abs, lineNo)
		if rerr != nil {
			return nil, rerr
		}
		pl.References = append(pl.References, Reference{
			Index:      idx,
			URI:        line,
			FilePath:   fp,
			StartNS:    startNS,
			DurationNS: pendingDur,
			Source:     abs,
			Line:       lineNo,
		})
		startNS += pendingDur
		idx++
		haveDur = false
		pendingDur = 0
	}
	if serr := scanner.Err(); serr != nil {
		return nil, model.NewError(model.CatMalformedManifest, abs, serr.Error())
	}
	if !sawHeader {
		return nil, model.NewError(model.CatMalformedManifest, abs, "missing #EXTM3U header")
	}
	if len(pl.References) == 0 {
		return nil, model.NewError(model.CatMalformedManifest, abs, "playlist contains no segments")
	}
	return pl, nil
}

// parseEXTINF parses the seconds field of an EXTINF tag (float seconds),
// rejecting zero/negative values, and returns whole nanoseconds.
func parseEXTINF(field string) (int64, error) {
	field = strings.TrimSpace(field)
	if comma := strings.IndexByte(field, ','); comma >= 0 {
		field = field[:comma]
	}
	secs, err := strconv.ParseFloat(strings.TrimSpace(field), 64)
	if err != nil {
		return 0, err
	}
	if secs <= 0 {
		return 0, &invalidDurationError{value: field}
	}
	return int64(secs * 1e9), nil
}

type invalidDurationError struct{ value string }

func (e *invalidDurationError) Error() string {
	return "invalid or non-positive EXTINF duration: " + e.value
}
