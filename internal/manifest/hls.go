package manifest

import (
	"bufio"
	"bytes"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"mediad/internal/clock"
	"mediad/internal/errorsx"
)

// ParseHLS parses an HLS media playlist from r. path is used both as the
// identifier in structured errors and as the base for resolving segment
// URIs to local paths.
//
// Supported tags: #EXTM3U, #EXT-X-VERSION, #EXT-X-TARGETDURATION,
// #EXT-X-MEDIA-SEQUENCE, #EXTINF, #EXT-X-DISCONTINUITY,
// #EXT-X-BYTERANGE, #EXT-X-ENDLIST. Parsing fails with a structured
// error on invalid durations, segment gaps or timeline regression.
func ParseHLS(r io.Reader, path string, lim Limits) (*Playlist, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), int(lim.MaxFileBytes))

	rep := &Representation{ID: "hls/0", BandwidthBps: DefaultTargetBps}
	seq := 0
	haveSeq := false
	pendingDisc := false
	started := false
	var pendingRange *ByteRange
	var pendingDur int64 = -1

	flush := func(uri string) error {
		if pendingDur < 0 {
			return errorsx.New(errorsx.CatMalformed, path, seq,
				"segment URI without preceding EXTINF")
		}
		seg := &Segment{
			Index:         seq,
			URI:           uri,
			DurationNanos: pendingDur,
			Discontinuity: pendingDisc,
			Range:         pendingRange,
		}
		if err := validateSegment(path, seg, lim); err != nil {
			return err
		}
		if len(rep.Segments) >= lim.MaxSegments {
			return errorsx.New(errorsx.CatLimitExceeded, path, seq,
				"segment count exceeds configured limit")
		}
		rep.Segments = append(rep.Segments, seg)
		seq++
		pendingDur = -1
		pendingDisc = false
		pendingRange = nil
		return nil
	}

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "#") {
			if err := flush(line); err != nil {
				return nil, err
			}
			continue
		}
		tag, value, _ := strings.Cut(line, ":")
		switch tag {
		case "#EXTM3U":
			started = true
		case "#EXT-X-MEDIA-SEQUENCE":
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 {
				return nil, errorsx.New(errorsx.CatMalformed, path, -1,
					"invalid EXT-X-MEDIA-SEQUENCE: "+value)
			}
			if haveSeq && n != seq {
				return nil, errorsx.New(errorsx.CatTimeRegress, path, n,
					"redeclared media sequence differs from running sequence")
			}
			if !haveSeq {
				seq = n
				haveSeq = true
			}
		case "#EXTINF":
			dur, err := parseEXTINFDuration(value)
			if err != nil {
				return nil, errorsx.New(errorsx.CatInvalidDuration, path, seq, err.Error())
			}
			pendingDur = dur
		case "#EXT-X-DISCONTINUITY":
			pendingDisc = true
		case "#EXT-X-BYTERANGE":
			br, err := parseByteRange(value)
			if err != nil {
				return nil, errorsx.New(errorsx.CatBoxBoundary, path, seq, err.Error())
			}
			pendingRange = br
		case "#EXT-X-TARGETDURATION", "#EXT-X-VERSION", "#EXT-X-ENDLIST",
			"#EXT-X-PLAYLIST-TYPE", "#EXT-X-INDEPENDENT-SEGMENTS",
			"#EXT-X-MAP", "#EXT-X-ALLOW-CACHE":
			// Recognized metadata; no structural impact for local fixtures.
		default:
			if strings.HasPrefix(tag, "#EXT-X-") {
				return nil, errorsx.New(errorsx.CatMalformed, path, -1,
					"unsupported HLS tag: "+tag)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, errorsx.Wrap(errorsx.CatMalformed, path, -1, err)
	}
	if !started {
		return nil, errorsx.New(errorsx.CatMalformed, path, -1, "missing #EXTM3U header")
	}
	if len(rep.Segments) == 0 {
		return nil, errorsx.New(errorsx.CatMissingSegment, path, -1,
			"playlist declares no segments")
	}
	if err := finalizeTimeline(path, rep, lim); err != nil {
		return nil, err
	}
	return &Playlist{Kind: "hls", Path: path, TargetBps: rep.BandwidthBps,
		Representations: []*Representation{rep}}, nil
}

// parseEXTINFDuration parses "<duration>,[title]".
func parseEXTINFDuration(value string) (int64, error) {
	durText, _, _ := strings.Cut(value, ",")
	seconds, err := strconv.ParseFloat(strings.TrimSpace(durText), 64)
	if err != nil || seconds <= 0 {
		return 0, strconv.ErrSyntax
	}
	return clock.SecondsToNanos(seconds), nil
}

// parseByteRange parses "<length>[@<offset>]". A missing offset implies an
// implicit offset; local fixtures require explicit offsets to stay
// unambiguous.
func parseByteRange(value string) (*ByteRange, error) {
	parts := strings.SplitN(strings.TrimSpace(value), "@", 2)
	length, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || length <= 0 {
		return nil, strconv.ErrSyntax
	}
	if len(parts) != 2 {
		return nil, strconv.ErrSyntax
	}
	offset, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || offset < 0 {
		return nil, strconv.ErrSyntax
	}
	return &ByteRange{Offset: offset, Length: length}, nil
}

// finalizeTimeline assigns cumulative start times and enforces strict
// monotonic media sequence numbers.
func finalizeTimeline(path string, rep *Representation, lim Limits) error {
	var cursor int64
	expected := rep.Segments[0].Index
	for _, seg := range rep.Segments {
		if seg.Index != expected {
			return errorsx.New(errorsx.CatMissingSegment, path, expected,
				"gap or reorder in media sequence numbers")
		}
		seg.StartNanos = cursor
		cursor += seg.DurationNanos
		expected++
	}
	return nil
}

// ResolveLocal resolves every segment URI against the manifest directory
// and rejects paths escaping root, returning CatPathEscape errors.
func (p *Playlist) ResolveLocal(root string) error {
	baseDir := filepath.Dir(p.Path)
	for _, rep := range p.Representations {
		for _, seg := range rep.Segments {
			candidate := seg.URI
			if !filepath.IsAbs(candidate) {
				candidate = filepath.Join(baseDir, candidate)
			}
			candidate = filepath.Clean(candidate)
			rel, err := filepath.Rel(root, candidate)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return errorsx.New(errorsx.CatPathEscape, p.Path, seg.Index,
					"segment URI escapes workspace root: "+seg.URI)
			}
			seg.ResolvedPath = candidate
		}
	}
	return nil
}

// ReadAll is a small helper shared by parser callers and tests.
func ReadAll(r io.Reader) ([]byte, error) {
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
