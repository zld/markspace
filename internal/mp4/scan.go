// Package mp4 scans MP4 and fragmented MP4 files into a frame timeline in the
// canonical timebase.
//
// Two file shapes are supported:
//
//   - progressive MP4, where samples come from stts/ctts and get their byte
//     offsets from stsc/stco/co64;
//   - fragmented MP4, where every moof contributes samples through
//     tfhd/trun/tfdt.
//
// The scanner keeps the decode time and the composition (presentation) time
// separate, so a B-frame reorder delta is visible and a variable frame rate is
// derived from the real sample durations rather than from an assumed constant
// rate. Every structural problem is reported as a structured error with the
// input byte offset, and a truncated file never yields fabricated frames.
package mp4

import (
	"fmt"
	"io"
	"sort"

	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

// Limits bounds scanner resource use. Values are per scan.
type Limits struct {
	// MaxBoxes is the largest number of top-level boxes accepted.
	MaxBoxes int
	// MaxSamples is the largest number of frames across all tracks.
	MaxSamples int
	// MaxFileBytes is the largest input size accepted.
	MaxFileBytes int64
	// MaxTrackSize bounds a single box payload in bytes.
	MaxBoxBytes int64
}

// DefaultLimits returns delivery-sized defaults.
func DefaultLimits() Limits {
	return Limits{
		MaxBoxes:     100000,
		MaxSamples:   2000000,
		MaxFileBytes: 2 << 30, // 2 GiB
		MaxBoxBytes:  512 << 20,
	}
}

// Kind classifies a track from its handler type.
type Kind uint8

const (
	// KindOther is a track whose handler is not audio or video.
	KindOther Kind = iota
	// KindVideo is a video track.
	KindVideo
	// KindAudio is an audio track.
	KindAudio
)

// String renders the kind.
func (k Kind) String() string {
	switch k {
	case KindVideo:
		return "video"
	case KindAudio:
		return "audio"
	default:
		return "other"
	}
}

// Sample is one frame in canonical ticks.
type Sample struct {
	// Number is the one-based sample number within its track.
	Number int
	// Decode is the decode time in canonical ticks.
	Decode int64
	// Composition is the presentation time in canonical ticks.
	Composition int64
	// Duration is the sample duration in canonical ticks.
	Duration int64
	// Size is the sample size in bytes.
	Size uint32
	// Offset is the absolute byte offset of the sample payload, or -1 for
	// fragmented input where offsets are resolved against tfhd/trun.
	Offset int64
	// Keyframe reports whether the sample is a sync sample.
	Keyframe bool
}

// Track is the scanned timeline of one track.
type Track struct {
	ID        uint32
	Kind      Kind
	Handler   [4]byte
	Timescale uint32
	// Name is a stable logical name such as "video:1".
	Name    string
	Samples []Sample
	// Fragment reports whether the samples came from moof boxes.
	Fragment bool
}

// Timeline is the scan result.
type Timeline struct {
	Tracks []Track
	// Fragmented reports whether the file used moof boxes.
	Fragmented bool
	// FastStart reports whether moov preceded mdat.
	FastStart bool
	// BytesRead is the input size examined.
	BytesRead int64
}

// Keyframes returns the composition times of sync samples for a track, in
// ascending order.
func (t *Track) Keyframes() []int64 {
	var out []int64
	for _, s := range t.Samples {
		if s.Keyframe {
			out = append(out, s.Composition)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// findKind maps a handler type to Kind.
func findKind(h [4]byte) Kind {
	switch h {
	case [4]byte{'v', 'i', 'd', 'e'}:
		return KindVideo
	case [4]byte{'s', 'o', 'u', 'n'}:
		return KindAudio
	default:
		return KindOther
	}
}

// name builds a stable logical track name.
func name(kind Kind, id uint32) string {
	return fmt.Sprintf("%s:%d", kind, id)
}

// Scan reads r and returns its frame timeline. r must be seekable. Errors from
// malformed or truncated input are structured; a partial timeline is never
// returned with a nil error.
func Scan(r io.ReadSeeker, tb clock.Timebase, lim Limits) (*Timeline, error) {
	if err := tb.Validate(); err != nil {
		return nil, err
	}
	if lim.MaxBoxes <= 0 || lim.MaxSamples <= 0 || lim.MaxFileBytes <= 0 || lim.MaxBoxBytes <= 0 {
		return nil, mserr.New(mserr.OutOfBounds, "mp4.scan", "invalid scan limits")
	}
	size, err := fileSize(r)
	if err != nil {
		return nil, err
	}
	if size > lim.MaxFileBytes {
		return nil, mserr.New(mserr.OutOfBounds, "mp4.scan", "file size %d exceeds limit %d", size, lim.MaxFileBytes)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	top, err := readTopLevel(r, size, lim)
	if err != nil {
		return nil, err
	}
	tl := &Timeline{BytesRead: size}
	// FastStart: moov appears before the first mdat.
	seenMdat := false
	for _, bi := range top {
		switch bi.typ {
		case "moov":
			tl.FastStart = !seenMdat
		case "mdat":
			seenMdat = true
		}
	}
	refs, err := collect(r)
	if err != nil {
		return nil, err
	}
	var list mserr.List
	trackIndex := map[uint32]*Track{}
	for _, bi := range top {
		switch bi.typ {
		case "moov":
			tracks, err := scanMoov(r, refs, bi, tb, lim)
			if err != nil {
				list.Add(err)
			}
			for i := range tracks {
				t := tracks[i]
				if _, dup := trackIndex[t.ID]; dup {
					list.Add(mserr.New(mserr.InvalidBox, "mp4.scan", "duplicate track id %d", t.ID).WithByte(int64(bi.off)))
					continue
				}
				trackIndex[t.ID] = &t
				tl.Tracks = append(tl.Tracks, t)
			}
		}
	}
	if list.Err() != nil {
		return nil, list.Err()
	}
	// Fragmented input: apply each moof to its track.
	for _, bi := range top {
		if bi.typ != "moof" {
			continue
		}
		tl.Fragmented = true
		if err := scanMoofInto(r, refs, bi, tb, lim, trackIndex); err != nil {
			list.Add(err)
		}
	}
	if list.Err() != nil {
		return nil, list.Err()
	}
	// Progressive samples must point inside an mdat. A sample whose offset
	// or extent falls outside every mdat would describe bytes that are not
	// media, so it is a structural error rather than a usable frame.
	var mdats [][2]int64
	for _, bi := range top {
		if bi.typ == "mdat" {
			mdats = append(mdats, [2]int64{bi.off + bi.header, bi.off + bi.size})
		}
	}
	if !tl.Fragmented && len(mdats) > 0 {
		for i := range tl.Tracks {
			for _, s := range tl.Tracks[i].Samples {
				if s.Offset < 0 {
					continue
				}
				if !withinAny(mdats, s.Offset, int64(s.Size)) {
					list.Add(mserr.New(mserr.InvalidSample, "mp4.scan",
						"track %s sample %d at %d+%d lies outside every mdat",
						tl.Tracks[i].Name, s.Number, s.Offset, s.Size).
						WithTrack(tl.Tracks[i].Name).WithByte(s.Offset))
					break
				}
			}
		}
	}
	if list.Err() != nil {
		return nil, list.Err()
	}
	// Re-read the final track slices (append in scanMoofInto updated them).
	tl.Tracks = tl.Tracks[:0]
	for _, t := range orderTracks(trackIndex) {
		tl.Tracks = append(tl.Tracks, *t)
	}
	total := 0
	for i := range tl.Tracks {
		sortSamples(tl.Tracks[i].Samples)
		total += len(tl.Tracks[i].Samples)
		if total > lim.MaxSamples {
			list.Add(mserr.New(mserr.OutOfBounds, "mp4.scan", "more than %d samples", lim.MaxSamples))
		}
	}
	if list.Err() != nil {
		return nil, list.Err()
	}
	return tl, nil
}

func orderTracks(m map[uint32]*Track) []*Track {
	out := make([]*Track, 0, len(m))
	for _, t := range m {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func sortSamples(s []Sample) {
	sort.SliceStable(s, func(i, j int) bool {
		if s[i].Decode != s[j].Decode {
			return s[i].Decode < s[j].Decode
		}
		return s[i].Number < s[j].Number
	})
}

func fileSize(r io.ReadSeeker) (int64, error) {
	cur, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	end, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	if _, err := r.Seek(cur, io.SeekStart); err != nil {
		return 0, err
	}
	return end, nil
}

// box describes a top-level box location.
type box struct {
	typ  string
	off  int64
	size int64
	// header is the header size in bytes.
	header int64
}

// readTopLevel walks the top-level boxes and validates that each fits inside
// the file. Truncation is reported with the byte offset of the offending box.
func readTopLevel(r io.ReadSeeker, size int64, lim Limits) ([]box, error) {
	var out []box
	off := int64(0)
	for off < size {
		if len(out) >= lim.MaxBoxes {
			return nil, mserr.New(mserr.OutOfBounds, "mp4.scan", "more than %d boxes", lim.MaxBoxes).WithByte(off)
		}
		if size-off < 8 {
			return nil, mserr.New(mserr.TruncatedInput, "mp4.scan",
				"trailing %d bytes cannot form a box header", size-off).WithByte(off)
		}
		var hdr [16]byte
		if _, err := r.Seek(off, io.SeekStart); err != nil {
			return nil, err
		}
		if _, err := io.ReadFull(r, hdr[:8]); err != nil {
			return nil, mserr.New(mserr.TruncatedInput, "mp4.scan", "short box header").WithByte(off)
		}
		boxSize := int64(be32(hdr[0:4]))
		typ := string(hdr[4:8])
		header := int64(8)
		if boxSize == 1 {
			if size-off < 16 {
				return nil, mserr.New(mserr.TruncatedInput, "mp4.scan", "short large box header").WithByte(off)
			}
			if _, err := io.ReadFull(r, hdr[8:16]); err != nil {
				return nil, mserr.New(mserr.TruncatedInput, "mp4.scan", "short large box header").WithByte(off)
			}
			boxSize = int64(be64(hdr[8:16]))
			header = 16
		} else if boxSize == 0 {
			// Extends to end of file.
			boxSize = size - off
		}
		if boxSize < header {
			return nil, mserr.New(mserr.InvalidBox, "mp4.scan",
				"box %q at %d has size %d smaller than header %d", typ, off, boxSize, header).WithByte(off)
		}
		if boxSize > lim.MaxBoxBytes {
			return nil, mserr.New(mserr.OutOfBounds, "mp4.scan",
				"box %q size %d exceeds limit %d", typ, boxSize, lim.MaxBoxBytes).WithByte(off)
		}
		if off+boxSize > size {
			return nil, mserr.New(mserr.TruncatedInput, "mp4.scan",
				"box %q at %d claims %d bytes but only %d remain", typ, off, boxSize, size-off).WithByte(off)
		}
		out = append(out, box{typ: typ, off: off, size: boxSize, header: header})
		off += boxSize
	}
	return out, nil
}

// withinAny reports whether [off, off+size) lies inside any of the ranges.
func withinAny(ranges [][2]int64, off, size int64) bool {
	if size < 0 {
		return false
	}
	end := off + size
	for _, r := range ranges {
		if off >= r[0] && end <= r[1] {
			return true
		}
	}
	return false
}

func be32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func be64(b []byte) uint64 {
	return uint64(be32(b[0:4]))<<32 | uint64(be32(b[4:8]))
}
