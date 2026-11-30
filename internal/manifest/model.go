// Package manifest parses HLS media playlists and DASH MPDs into one common
// in-memory model expressed on the package-wide nanosecond time base
// (see internal/clock). All validation failures are returned as structured
// errorsx.Error values carrying path, segment index and category.
package manifest

import (
	"fmt"

	"mediad/internal/errorsx"
)

// DefaultTargetBps is the assumed stream bitrate when a manifest format
// (plain HLS media playlist) does not declare bandwidth itself.
const DefaultTargetBps = 800_000

// Limits are the hard input limits enforced while parsing and resolving
// manifests. They keep local fixtures bounded and make overflow checks
// explicit.
type Limits struct {
	// MaxFileBytes is the maximum size of any single referenced file.
	MaxFileBytes int64
	// MaxSegmentNanos is the maximum duration of one segment.
	MaxSegmentNanos int64
	// MaxSegments bounds the number of segments per representation.
	MaxSegments int
}

// DefaultLimits returns the standard fixture limits: 16 MiB files, 30 s
// segments, 4096 segments per representation.
func DefaultLimits() Limits {
	return Limits{
		MaxFileBytes:    16 << 20,
		MaxSegmentNanos: 30 * 1_000_000_000,
		MaxSegments:     4096,
	}
}

// ByteRange is a byte offset/length pair as used by HLS EXT-X-BYTERANGE
// and DASH SegmentURL@mediaRange.
type ByteRange struct {
	Offset int64
	Length int64
}

// End returns the offset immediately after the range (exclusive).
func (b ByteRange) End() int64 { return b.Offset + b.Length }

// Segment is one media segment inside a representation. All time fields
// are nanoseconds on the shared clock base.
type Segment struct {
	// Index is the media sequence number (HLS MEDIA-SEQUENCE based,
	// DASH startNumber based).
	Index int
	// URI is the segment reference exactly as written in the manifest.
	URI string
	// StartNanos is the cumulative timeline start of the segment.
	StartNanos int64
	// DurationNanos is the declared duration of the segment.
	DurationNanos int64
	// Discontinuity marks an HLS EXT-X-DISCONTINUITY boundary.
	Discontinuity bool
	// Range is the optional declared byte range; nil means the whole file.
	Range *ByteRange
	// ResolvedPath is filled by Playlist.ResolveLocal; empty before that.
	ResolvedPath string
}

// Representation groups segments sharing one encoded rendition.
type Representation struct {
	// ID is the rendition identifier (DASH Representation id, synthetic
	// "hls/0" for HLS media playlists).
	ID string
	// BandwidthBps is the declared or assumed target bitrate in bps.
	BandwidthBps int
	// Timescale is the media timescale used by the segments (0 for HLS,
	// where durations come from EXTINF seconds).
	Timescale uint32
	// Segments is the ordered segment list.
	Segments []*Segment
}

// Playlist is the normalized result of parsing either manifest format.
type Playlist struct {
	// Kind is "hls" or "dash".
	Kind string
	// Path is the manifest path used in structured errors.
	Path string
	// TargetBps is the stream target bitrate in bps.
	TargetBps int
	// Representations holds the parsed renditions (one for plain HLS).
	Representations []*Representation
}

// AllSegments returns every segment across representations in a stable
// order (representation order, then segment index).
func (p *Playlist) AllSegments() []*Segment {
	var out []*Segment
	for _, rep := range p.Representations {
		out = append(out, rep.Segments...)
	}
	return out
}

// validateSegment applies common duration/limit checks and returns a
// structured error positioned on the given segment index.
func validateSegment(path string, seg *Segment, lim Limits) error {
	if seg.DurationNanos <= 0 {
		return errorsx.New(errorsx.CatInvalidDuration, path, seg.Index,
			"non-positive segment duration")
	}
	if seg.DurationNanos > lim.MaxSegmentNanos {
		return errorsx.New(errorsx.CatInvalidDuration, path, seg.Index,
			"segment duration exceeds configured limit")
	}
	if seg.Range != nil && (seg.Range.Offset < 0 || seg.Range.Length <= 0) {
		return errorsx.New(errorsx.CatBoxBoundary, path, seg.Index,
			"invalid declared byte range")
	}
	return nil
}

// RequireSegmentsOnDisk fails with CatMissingSegment when the manifest
// references fewer segments than the number of segment files present in
// the media directory. This catches a partial/truncated manifest that
// silently drops the tail of a recording. expectedCount is the authoritative
// segment count (e.g. generated assets known to the caller).
func (p *Playlist) RequireSegmentsOnDisk(expectedCount int) error {
	seen := 0
	for _, rep := range p.Representations {
		seen += len(rep.Segments)
	}
	if seen < expectedCount {
		missing := seen
		return errorsx.New(errorsx.CatMissingSegment, p.Path, missing,
			fmt.Sprintf("manifest lists %d segments but %d assets exist on disk",
				seen, expectedCount))
	}
	return nil
}
