// Package media parses local ISO BMFF / fragmented MP4 inputs and timed
// metadata, recovers RTP packet streams, and aligns representations onto one
// media timeline.
package media

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"github.com/abema/go-mp4"

	"mediad/timeline"
)

// Sample is one coded sample of a track. Times are in the track's timescale.
type Sample struct {
	Index    int    `json:"index"`
	Decode   uint64 `json:"decode"`
	Duration uint32 `json:"duration"`
	Size     uint32 `json:"size"`
	Offset   int64  `json:"offset"`
	Sync     bool   `json:"sync"`
	Compose  int32  `json:"compose,omitempty"`
}

// Fragment is one moof+mdat pair for a single track.
type Fragment struct {
	Index    int      `json:"index"`
	MoofOff  int64    `json:"moof_off"`
	MoofSize int64    `json:"moof_size"`
	MdatOff  int64    `json:"mdat_off"`
	MdatSize int64    `json:"mdat_size"`
	BaseTime uint64   `json:"base_time"`
	Samples  []Sample `json:"samples"`
}

// Track is one presentation track. Fragmented inputs fill Fragments; the
// legacy stbl path fills Samples directly.
type Track struct {
	ID        uint32     `json:"id"`
	Name      string     `json:"name"`
	Handler   string     `json:"handler"`
	Timescale uint32     `json:"timescale"`
	Duration  uint64     `json:"duration"`
	Width     uint16     `json:"width,omitempty"`
	Height    uint16     `json:"height,omitempty"`
	LengthSz  int        `json:"length_size"`
	Fragments []Fragment `json:"fragments,omitempty"`
	Samples   []Sample   `json:"samples,omitempty"`
}

// Presentation is a parsed input asset.
type Presentation struct {
	Path           string    `json:"path"`
	MovieTimescale uint32    `json:"movie_timescale"`
	Tracks         []Track   `json:"tracks"`
	Emsgs          []Emsg    `json:"emsgs,omitempty"`
	Chapters       []Chapter `json:"chapters,omitempty"`
	ID3            []ID3Tag  `json:"id3,omitempty"`
	// Regions split bytes that affect parsing from metadata-only payloads.
	Regions indexRegions `json:"-"`
	// ParseDigest identifies the structure (tracks, fragments) for fingerprints.
	ParseDigest string `json:"parse_digest"`
	// image is the whole file, retained so sample bytes can be sliced
	// without re-reading. It is never serialised.
	image []byte
}

// SampleBytes returns the coded bytes of one sample.
func (p *Presentation) SampleBytes(s Sample) ([]byte, bool) {
	if s.Offset < 0 || s.Offset+int64(s.Size) > int64(len(p.image)) {
		return nil, false
	}
	return p.image[s.Offset : s.Offset+int64(s.Size)], true
}

type indexRegions struct {
	Container []Span
	Metadata  []Span
}

// Span is a byte range; it mirrors index.Span without importing index.
type Span struct{ Off, Len int64 }

// box is one parsed box header plus a payload slice into the file image.
type box struct {
	Type    string
	Off     int64
	Size    int64
	Hdr     int64
	Payload []byte
}

var containerTypes = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true, "stbl": true,
	"mvex": true, "moof": true, "traf": true, "udta": true, "edts": true,
	"dinf": true, "mfra": true, "stsd": true, "sinf": true, "schi": true,
}

// splitBoxes walks one nesting level of an in-memory file image. base is the
// absolute file offset of img[0]; every returned box carries absolute offsets.
// Malformed sizes terminate the level and record a fatal issue anchored at the
// offending byte rather than attempting resynchronisation.
func splitBoxes(img []byte, base int64, path string, issues *timeline.Issues) []box {
	var out []box
	pos := int64(0)
	for pos < int64(len(img)) {
		if int64(len(img))-pos < 8 {
			issues.Add(timeline.NewIssue(timeline.CodeTruncatedBox, timeline.SeverityFatal,
				timeline.SourceLoc{Path: path, Offset: base + pos},
				"%d trailing bytes are shorter than a box header", int64(len(img))-pos))
			return out
		}
		size := int64(binary.BigEndian.Uint32(img[pos:]))
		typ := string(img[pos+4 : pos+8])
		hdr := int64(8)
		switch size {
		case 0:
			size = int64(len(img)) - pos
		case 1:
			if int64(len(img))-pos < 16 {
				issues.Add(timeline.NewIssue(timeline.CodeTruncatedBox, timeline.SeverityFatal,
					timeline.SourceLoc{Path: path, Offset: base + pos},
					"large box header for %q is truncated", typ))
				return out
			}
			size = int64(binary.BigEndian.Uint64(img[pos+8:]))
			hdr = 16
		}
		if size < hdr {
			issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal,
				timeline.SourceLoc{Path: path, Offset: base + pos},
				"box %q declares size %d below header size %d", typ, size, hdr))
			return out
		}
		if pos+size > int64(len(img)) {
			issues.Add(timeline.NewIssue(timeline.CodeTruncatedBox, timeline.SeverityFatal,
				timeline.SourceLoc{Path: path, Offset: base + pos},
				"box %q declares %d bytes but only %d remain", typ, size, int64(len(img))-pos))
			return out
		}
		out = append(out, box{Type: typ, Off: base + pos, Size: size, Hdr: hdr, Payload: img[pos+hdr : pos+size]})
		pos += size
	}
	return out
}

// child returns the first child of the given type.
func child(b box, typ string) (box, bool) {
	for _, c := range splitBoxes(b.Payload, b.Off+b.Hdr, "", &timeline.Issues{}) {
		if c.Type == typ {
			return c, true
		}
	}
	return box{}, false
}

func unmarshalBox(b box, dst mp4.IBox) error {
	if len(b.Payload) == 0 {
		return fmt.Errorf("box %q at %d has no payload", b.Type, b.Off)
	}
	n, err := mp4.Unmarshal(bytes.NewReader(b.Payload), uint64(len(b.Payload)), dst, mp4.Context{})
	if err != nil {
		return err
	}
	if int(n) > len(b.Payload) {
		return fmt.Errorf("box %q consumed %d of %d payload bytes", b.Type, n, len(b.Payload))
	}
	return nil
}

// ParseFile reads a local MP4/fMP4 file. Fatal issues (truncation, illegal
// lengths) are returned with the exact source offset; the presentation is
// still returned on a best-effort basis so callers can explain the failure.
func ParseFile(path string) (*Presentation, timeline.Issues, error) {
	data, err := readWhole(path)
	if err != nil {
		return nil, nil, err
	}
	p := &Presentation{Path: path, image: data}
	var issues timeline.Issues
	top := splitBoxes(data, 0, path, &issues)

	for _, b := range top {
		switch b.Type {
		case "ftyp":
			var f mp4.Ftyp
			if err := unmarshalBox(b, &f); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal,
					timeline.SourceLoc{Path: path, Offset: b.Off}, "ftyp: %v", err))
			}
		case "moov":
			p.parseMoov(b, &issues)
		case "emsg":
			p.parseEmsg(b, 0, &issues)
		case "id3 ":
			p.parseTopID3(b, &issues)
		case "moof":
			p.parseMoof(b, top, &issues)
		case "mdat":
			p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Hdr})
		default:
			p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Size})
		}
	}
	p.finishRegions(data)
	p.ParseDigest = parseDigest(p)
	return p, issues, nil
}

// readWhole loads the file image. Files above the cap are rejected instead of
// being streamed, because every offset in this package is an absolute file
// offset and the demo material is small.
const maxInputBytes = 1 << 30

func readWhole(path string) ([]byte, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("media: open %s: %w", path, err)
	}
	defer fh.Close()
	f, err := io.ReadAll(io.LimitReader(fh, maxInputBytes+1))
	if err != nil {
		return nil, fmt.Errorf("media: read %s: %w", path, err)
	}
	if len(f) > maxInputBytes {
		return nil, fmt.Errorf("media: %s exceeds %d bytes", path, maxInputBytes)
	}
	return f, nil
}
