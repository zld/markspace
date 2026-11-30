package manifest

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"strconv"
	"strings"

	"archive-lab/internal/media"
)

// hlsTimescale is the synthetic timescale used for EXTINF decimal seconds:
// durations are stored directly in integer nanoseconds.
const hlsTimescale uint32 = uint32(media.NanoPerSecond)

const maxPlaylistNest = 4

// ParseHLS reads a local HLS master or media playlist. Master playlists are
// expanded recursively; every nested media playlist becomes one
// representation. A parsing error on any nested file aborts the whole call.
func ParseHLS(ctx context.Context, root, path string) (*Playlist, error) {
	rep, refs, err := parseHLSFile(ctx, root, path, 0)
	if err != nil {
		return nil, err
	}
	pl := &Playlist{
		Kind:            KindHLS,
		Path:            path,
		Representations: rep,
		ReferencedFiles: refs,
	}
	if len(rep) > 0 {
		pl.Independent = true
	}
	return pl, nil
}

func parseHLSFile(ctx context.Context, root, path string, depth int) ([]*Representation, []string, error) {
	if depth > maxPlaylistNest {
		return nil, nil, media.Locate("hls", media.Location{Path: path},
			media.ErrInvalidDuration, "master playlist nesting too deep")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, media.Locate("hls", media.Location{Path: path}, err, "read playlist")
	}
	lines := bytes.Split(data, []byte("\n"))
	// Classify the playlist first: any URI line follows a stream tag in
	// masters but an EXTINF in media playlists, so the kind must be known
	// before the first URI is processed.
	isMaster := classifyHLSMaster(lines)

	var (
		segments    []Segment
		refs        []string
		headerOK    bool
		ended       bool
		seq         uint64
		targetNs    int64
		pendingDur  int64
		pendingLoc  media.Location
		havePending bool
		nextMapURI  string
		repMapURI   string
	)
	lineNo := 0
	for _, raw := range lines {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		line := strings.TrimSpace(string(raw))
		lineNo++
		loc := media.Location{Path: path, Line: lineNo}
		if line == "" {
			continue
		}
		if !headerOK {
			if line != "#EXTM3U" {
				return nil, nil, media.Locate("hls", loc, media.ErrInvalidDuration,
					"missing #EXTM3U header")
			}
			headerOK = true
			continue
		}
		if !strings.HasPrefix(line, "#") {
			if isMaster {
				// Variant URI; expansion happens after the scan completes.
				continue
			}
			// Segment URI: a pending EXTINF is mandatory in a media playlist.
			if !havePending {
				return nil, nil, media.Locate("hls", loc, media.ErrInvalidDuration,
					"segment URI without preceding #EXTINF")
			}
			uri, err := ResolveUnderRoot(root, path, line)
			if err != nil {
				return nil, nil, err
			}
			seg := Segment{
				Seq:           len(segments),
				URI:           uri,
				InitURI:       nextMapURI,
				DurationNanos: pendingDur,
				Timescale:     hlsTimescale,
				RawDuration:   pendingDur,
				Loc:           loc,
			}
			segments = append(segments, seg)
			refs = append(refs, uri)
			if nextMapURI != "" {
				refs = append(refs, nextMapURI)
			}
			havePending = false
			pendingDur = 0
			continue
		}
		tag, value := splitTag(line)
		switch tag {
		case "#EXT-X-STREAM-INF", "#EXT-X-MEDIA":
			if tag == "#EXT-X-MEDIA" {
				if u := tagAttr(value, "URI"); u != "" {
					resolved, err := ResolveUnderRoot(root, path, u)
					if err != nil {
						return nil, nil, err
					}
					refs = append(refs, resolved)
				}
			}
		case "#EXT-X-TARGETDURATION":
			secs, err := parsePositiveInt(value, loc)
			if err != nil {
				return nil, nil, err
			}
			targetNs = int64(secs) * media.NanoPerSecond
		case "#EXT-X-MEDIA-SEQUENCE":
			n, err := parsePositiveInt(value, loc)
			if err != nil {
				return nil, nil, err
			}
			seq = uint64(n)
		case "#EXTINF":
			token := strings.TrimSpace(strings.Split(value, ",")[0])
			ns, err := media.DecimalSecondsToNanos(token)
			if err != nil {
				return nil, nil, media.Locate("hls", loc, err, "illegal EXTINF duration")
			}
			if targetNs > 0 && ns > targetNs+media.NanoPerSecond {
				return nil, nil, media.Locate("hls", loc, media.ErrInvalidDuration,
					"segment exceeds target duration")
			}
			pendingDur, pendingLoc, havePending = ns, loc, true
		case "#EXT-X-MAP":
			u := tagAttr(value, "URI")
			if u == "" {
				return nil, nil, media.Locate("hls", loc, media.ErrInvalidDuration,
					"#EXT-X-MAP without URI")
			}
			uri, err := ResolveUnderRoot(root, path, u)
			if err != nil {
				return nil, nil, err
			}
			nextMapURI, repMapURI = uri, uri
			refs = append(refs, uri)
		case "#EXT-X-ENDLIST":
			ended = true
		}
	}
	if !headerOK {
		return nil, nil, media.Locate("hls", media.Location{Path: path},
			media.ErrInvalidDuration, "empty playlist")
	}
	if isMaster {
		return expandMaster(ctx, root, path, depth, data, refs)
	}
	if targetNs == 0 {
		return nil, nil, media.Locate("hls", media.Location{Path: path},
			media.ErrInvalidDuration, "media playlist missing #EXT-X-TARGETDURATION")
	}
	if len(segments) == 0 {
		return nil, nil, media.Locate("hls", media.Location{Path: path},
			media.ErrInvalidDuration, "media playlist has no segments")
	}
	if !ended {
		return nil, nil, media.Locate("hls", media.Location{Path: path},
			media.ErrInvalidDuration, "media playlist missing #EXT-X-ENDLIST")
	}
	if havePending {
		return nil, nil, media.Locate("hls", pendingLoc, media.ErrInvalidDuration,
			"EXTINF without following segment URI")
	}
	rep := &Representation{
		ID:            "video",
		Timescale:     hlsTimescale,
		MediaSequence: seq,
		Segments:      segments,
		InitURI:       repMapURI,
		Loc:           media.Location{Path: path},
	}
	return []*Representation{rep}, dedupRefs(refs), nil
}

// classifyHLSMaster reports whether lines describe a master playlist: a
// STREAM-INF or media-group tag immediately followed (modulo blanks) by a
// URI. Pure media tags never appear in that pattern.
func classifyHLSMaster(lines [][]byte) bool {
	for i, raw := range lines {
		line := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(line, "#EXT-X-STREAM-INF") &&
			!strings.HasPrefix(line, "#EXT-X-MEDIA") {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			next := strings.TrimSpace(string(lines[j]))
			if next == "" {
				continue
			}
			return !strings.HasPrefix(next, "#")
		}
	}
	return false
}

func expandMaster(ctx context.Context, root, path string, depth int,
	data []byte, refs []string) ([]*Representation, []string, error) {
	var reps []*Representation
	scanner := bufio.NewScanner(bytes.NewReader(data))
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		child, err := ResolveUnderRoot(root, path, line)
		if err != nil {
			return nil, nil, err
		}
		childReps, childRefs, err := parseHLSFile(ctx, root, child, depth+1)
		if err != nil {
			return nil, nil, err
		}
		for i, r := range childReps {
			r.ID = strconv.Itoa(len(reps) + i + 1)
			r.Loc = media.Location{Path: child}
			reps = append(reps, r)
		}
		refs = append(append(refs, child), childRefs...)
	}
	if len(reps) == 0 {
		return nil, nil, media.Locate("hls", media.Location{Path: path},
			media.ErrInvalidDuration, "master playlist references no media playlist")
	}
	return reps, dedupRefs(refs), nil
}
