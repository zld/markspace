// Package manifest parses local HLS media playlists and DASH MPDs with
// SegmentTemplate/SegmentTimeline into one common reference model, enforcing
// path containment, existence and duration validity with source annotations.
package manifest

import (
	"os"
	"path/filepath"
	"strings"

	"mediasync/model"
)

// Kind identifies the manifest format.
type Kind string

const (
	KindHLS  Kind = "HLS"
	KindDASH Kind = "DASH"
)

// Reference is one media segment entry resolved from a manifest.
type Reference struct {
	Index      int    // 0-based order on the media timeline
	URI        string // raw URI as written in the manifest
	FilePath   string // absolute, contained local path
	StartNS    int64  // declared start on the unified timeline (ns)
	DurationNS int64  // declared duration (ns)
	Source     string // manifest file the reference came from
	Line       int    // 1-based line/element position in the source
}

// Playlist is the parsed, validated common view of a manifest.
type Playlist struct {
	Kind       Kind
	Source     string
	Dir        string
	Timescale  uint32 // reference clock rate in Hz
	References []Reference
}

// CheckExistence verifies that every referenced segment file exists. Missing
// files are reported with the manifest source and reference line.
func (p *Playlist) CheckExistence() *model.MediaError {
	for _, ref := range p.References {
		info, err := os.Stat(ref.FilePath)
		if err != nil || info.IsDir() {
			return model.NewError(model.CatMissingSegment, ref.Source,
				"segment not found: "+ref.URI).AtOffset(int64(ref.Line))
		}
	}
	return nil
}

// resolvePath maps a manifest-relative URI to an absolute path and rejects
// any reference that escapes the manifest directory (path traversal).
func resolvePath(dir, uri, source string, line int) (string, error) {
	if uri == "" || strings.Contains(uri, "://") || strings.HasPrefix(uri, "//") {
		return "", model.NewError(model.CatMalformedManifest, source,
			"segment URI must be a local relative path").AtOffset(int64(line))
	}
	clean := filepath.Clean(filepath.Join(dir, uri))
	rel, err := filepath.Rel(dir, clean)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", model.NewError(model.CatPathTraversal, source,
			"segment reference escapes manifest directory: "+uri).AtOffset(int64(line))
	}
	return clean, nil
}
