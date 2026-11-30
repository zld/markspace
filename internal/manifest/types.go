// Package manifest parses HLS media playlists and DASH MPDs into a common
// segment reference model. Every referenced segment must resolve inside the
// working directory: absolute references, drive-style paths and parent
// traversal escaping the root are rejected, and missing segments are
// reported together with their manifest line position.
package manifest

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"continuity/internal/fault"
)

// SegmentRef is one media segment referenced by a manifest. Line is the
// 1-based manifest line (HLS) or element ordinal (DASH) that produced it.
type SegmentRef struct {
	URI      string
	AbsPath  string
	Line     int
	Index    int
	Timescale uint32
}

// Playlist is the normalized view of either an HLS media playlist or a
// single-period DASH MPD.
type Playlist struct {
	Kind     string // "hls" or "dash"
	Root     string
	Manifest string
	Segments []SegmentRef
}

// SafeJoin resolves ref against root and guarantees lexical containment.
// The returned path is always absolute; an error is returned when the
// reference would escape root or is not a plain relative locator.
func SafeJoin(root, ref string) (string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(ref) || strings.HasPrefix(ref, "/") ||
		strings.HasPrefix(ref, "\\") || strings.Contains(ref, ":\\") {
		return "", fault.New(fault.KindInvalidPath, ref, -1, "manifest",
			fmt.Errorf("absolute or drive-qualified reference rejected: %q", ref))
	}
	clean := filepath.Clean(filepath.Join(rootAbs, filepath.FromSlash(ref)))
	if clean != rootAbs && !strings.HasPrefix(clean, rootAbs+string(filepath.Separator)) {
		return "", fault.New(fault.KindInvalidPath, ref, -1, "manifest",
			fmt.Errorf("reference escapes working directory: %q", ref))
	}
	return clean, nil
}

// Open opens and verifies a manifest file, returning its absolute location
// alongside a buffered reader.
func Open(root, name string) (string, io.Reader, error) {
	manifestPath, err := SafeJoin(root, name)
	if err != nil {
		return "", nil, err
	}
	f, err := os.Open(manifestPath)
	if err != nil {
		return "", nil, fault.New(fault.KindMissing, name, -1, "manifest", err)
	}
	return manifestPath, bufio.NewReader(f), nil
}

func appendRef(p *Playlist, uri string, line, index int) error {
	abs, err := SafeJoin(p.Root, uri)
	if err != nil {
		return fault.AtLine(err.(*fault.Error), line)
	}
	p.Segments = append(p.Segments, SegmentRef{
		URI: uri, AbsPath: abs, Line: line, Index: index,
	})
	return nil
}

// Parse dispatches on the file extension to the HLS or DASH parser.
func Parse(root, name string) (*Playlist, error) {
	switch filepath.Ext(name) {
	case ".m3u8", ".m3u":
		return ParseHLS(root, name)
	case ".mpd", ".xml":
		return ParseDASH(root, name)
	default:
		return nil, fault.New(fault.KindManifest, name, -1, "manifest",
			fmt.Errorf("unsupported manifest extension: %q", filepath.Ext(name)))
	}
}

// CheckSegments reports every referenced segment that is absent on disk.
// Each error carries the manifest line/ordinal where the URI appeared.
func CheckSegments(p *Playlist) []error {
	var errs []error
	for i := range p.Segments {
		s := &p.Segments[i]
		info, err := os.Stat(s.AbsPath)
		if err != nil {
			fe := fault.New(fault.KindMissing, p.Manifest, -1,
				"manifest", fmt.Errorf("segment %q: %w", s.URI, err))
			errs = append(errs, fault.AtLine(fe, s.Line))
			continue
		}
		if info.IsDir() {
			fe := fault.New(fault.KindMissing, p.Manifest, -1,
				"manifest", fmt.Errorf("segment %q is a directory", s.URI))
			errs = append(errs, fault.AtLine(fe, s.Line))
		}
	}
	return errs
}
