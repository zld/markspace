// Package manifest parses local HLS and DASH manifests into segment
// references. All references are confined to the input root directory;
// missing segments are reported with the manifest line or XML path.
package manifest

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"mediarepair/internal/model"
)

// MaxManifestSize bounds a single manifest file (bytes).
const MaxManifestSize = 1 << 20

// SegmentRef references one media segment from a manifest.
type SegmentRef struct {
	URI           string        // absolute path, inside Root
	Track         string        // representation/track id, "" for single-track HLS
	Duration      model.Instant // declared duration
	Index         int           // order within the manifest
	Discontinuity bool          // HLS discontinuity precedes this segment
	Line          int           // HLS manifest line (1-based), 0 if n/a
	XMLPath       string        // DASH element path, "" if n/a
}

// Playlist is a parsed manifest with resolved segment references.
type Playlist struct {
	Root          string // input root directory (absolute)
	ManifestPath  string
	Segments      []SegmentRef
	MediaSequence int64 // HLS only
}

// Parse reads path (HLS .m3u8 or DASH .mpd) and resolves all segment
// references under root. root must contain path.
func Parse(root, path string) (*Playlist, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := resolveRef(absRoot, filepath.Dir(absPath), filepath.Base(absPath)); err != nil {
		return nil, err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "manifest not found", Err: err}
	}
	if info.Size() > MaxManifestSize {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: fmt.Sprintf("manifest exceeds %d bytes", MaxManifestSize)}
	}
	switch strings.ToLower(filepath.Ext(absPath)) {
	case ".m3u8":
		return parseHLS(absRoot, absPath)
	case ".mpd":
		return parseDASH(absRoot, absPath)
	default:
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "unsupported manifest extension"}
	}
}

// resolveRef joins uri to dir and rejects anything escaping root.
func resolveRef(root, dir, uri string) (string, error) {
	if strings.Contains(uri, "://") || strings.HasPrefix(uri, "//") {
		return "", &model.Error{Stage: model.StageParse, File: uri, Reason: "remote or absolute-URI references are not allowed"}
	}
	clean := filepath.Clean(filepath.Join(dir, uri))
	rel, err := filepath.Rel(root, clean)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", &model.Error{Stage: model.StageParse, File: uri, Reason: "reference escapes input root directory"}
	}
	return clean, nil
}

// parseDecimal parses a non-negative decimal string (e.g. "6.006") into an
// exact rational instant in seconds, without floating point.
func parseDecimal(s string) (model.Instant, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return model.Instant{}, fmt.Errorf("empty decimal")
	}
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	}
	parts := strings.SplitN(s, ".", 2)
	intPart, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return model.Instant{}, fmt.Errorf("bad decimal %q", s)
	}
	ticks, den := intPart, int64(1)
	if len(parts) == 2 {
		frac := parts[1]
		for _, c := range frac {
			if c < '0' || c > '9' {
				return model.Instant{}, fmt.Errorf("bad decimal %q", s)
			}
		}
		for range frac {
			den *= 10
		}
		f, _ := strconv.ParseInt("0"+frac, 10, 64)
		ticks = ticks*den + f
	}
	if neg {
		ticks = -ticks
	}
	return model.Instant{Ticks: ticks, Base: model.Timebase{Num: 1, Den: den}}, nil
}

// parseHLS parses an HLS media playlist.
func parseHLS(root, path string) (*Playlist, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "cannot open manifest", Err: err}
	}
	defer f.Close()
	pl := &Playlist{Root: root, ManifestPath: path}
	var pendingDur *model.Instant
	discont := false
	lineNo := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			n, err := strconv.ParseInt(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"), 10, 64)
			if err != nil {
				return nil, &model.Error{Stage: model.StageParse, File: path, Offset: int64(lineNo), Reason: "bad media sequence", Err: err}
			}
			pl.MediaSequence = n
		case strings.HasPrefix(line, "#EXT-X-DISCONTINUITY"):
			discont = true
		case strings.HasPrefix(line, "#EXTINF:"):
			d, err := parseDecimal(strings.TrimSuffix(strings.TrimPrefix(line, "#EXTINF:"), ","))
			if err != nil {
				return nil, &model.Error{Stage: model.StageParse, File: path, Offset: int64(lineNo), Reason: "bad EXTINF", Err: err}
			}
			pendingDur = &d
		case strings.HasPrefix(line, "#"):
			// other tags ignored
		case line == "":
		default:
			uri, err := resolveRef(root, filepath.Dir(path), line)
			if err != nil {
				return nil, err
			}
			if _, err := os.Stat(uri); err != nil {
				return nil, &model.Error{Stage: model.StageParse, File: path, Offset: int64(lineNo), Reason: "segment not found: " + line}
			}
			dur := model.Instant{}
			if pendingDur != nil {
				dur = *pendingDur
			}
			pl.Segments = append(pl.Segments, SegmentRef{
				URI: uri, Duration: dur, Index: len(pl.Segments),
				Discontinuity: discont, Line: lineNo,
			})
			pendingDur, discont = nil, false
		}
	}
	if err := sc.Err(); err != nil {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "read error", Err: err}
	}
	if len(pl.Segments) == 0 {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "no segments in playlist"}
	}
	return pl, nil
}
