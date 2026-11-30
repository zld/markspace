package ingest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"strings"

	mp4 "github.com/abema/go-mp4"

	"mediapack/internal/model"
)

// mp4Containers are box types whose payload is a sequence of child boxes.
var mp4Containers = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true,
	"stbl": true, "dinf": true, "edts": true,
}

// mp4Box is one parsed box header.
type mp4Box struct {
	typ  string
	off  int64 // absolute offset of the size field
	size int64 // total box size including header
	hdr  int64 // header size
}

// ParseMP4 reads the project MP4 subset from path, walking boxes by their
// declared boundaries. Truncated headers and out-of-range sizes are
// reported with the file offset and the box field path.
func ParseMP4(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, model.New(model.CodeIO, "mp4:file", -1, "read %s: %v", path, err)
	}
	f := &File{Path: path, Format: "mp4"}
	p := &mp4Parser{data: data, file: f, tracks: map[int]*TrackMeta{}}
	if err := p.walk(0, int64(len(data)), "mp4"); err != nil {
		return nil, err
	}
	for i, t := range f.Tracks {
		t.TrackIndex = i
	}
	return f, nil
}

type mp4Parser struct {
	data   []byte
	file   *File
	tracks map[int]*TrackMeta // trak index -> track
}

// walk visits every box in data[start:end], recursing into containers.
// Path segments carry the per-parent occurrence index: "mp4.moov[0].trak[1]".
func (p *mp4Parser) walk(start, end int64, path string) error {
	off := start
	seen := map[string]int{}
	for off < end {
		b, err := p.header(off, end, path)
		if err != nil {
			return err
		}
		idx := seen[b.typ]
		seen[b.typ]++
		if err := p.visit(b, fmt.Sprintf("%s.%s[%d]", path, b.typ, idx)); err != nil {
			return err
		}
		off += b.size
	}
	return nil
}

// header parses one box header at off, validating it against end.
func (p *mp4Parser) header(off, end int64, path string) (mp4Box, error) {
	if end-off < 8 {
		return mp4Box{}, model.New(model.CodeTruncated, path+".box.header", off,
			"truncated box header: %d bytes left", end-off)
	}
	size := int64(binary.BigEndian.Uint32(p.data[off : off+4]))
	typ := string(p.data[off+4 : off+8])
	hdr := int64(8)
	if size == 1 {
		if end-off < 16 {
			return mp4Box{}, model.New(model.CodeTruncated, path+"."+typ+".largesize", off,
				"truncated largesize header")
		}
		size = int64(binary.BigEndian.Uint64(p.data[off+8 : off+16]))
		hdr = 16
	} else if size == 0 {
		size = end - off // box extends to the end of its parent
	}
	if size < hdr {
		return mp4Box{}, model.New(model.CodeOutOfRange, path+"."+typ+".size", off,
			"box size %d smaller than header %d", size, hdr)
	}
	if off+size > end {
		return mp4Box{}, model.New(model.CodeOutOfRange, path+"."+typ+".size", off,
			"box size %d exceeds %d remaining bytes", size, end-off)
	}
	return mp4Box{typ: typ, off: off, size: size, hdr: hdr}, nil
}

// visit handles one box: recurse into containers, decode known leaves.
// child is the box's full indexed path, e.g. "mp4.moov[0].trak[0].tkhd[0]".
func (p *mp4Parser) visit(b mp4Box, child string) error {
	if mp4Containers[b.typ] {
		return p.walk(b.off+b.hdr, b.off+b.size, child)
	}
	payload := p.data[b.off+b.hdr : b.off+b.size]
	switch b.typ {
	case "tkhd":
		var tk mp4.Tkhd
		if err := unmarshalBox(payload, &tk, child); err != nil {
			return err
		}
		t := p.track(child)
		t.TrackID = tk.TrackID
		t.Width = tk.Width >> 16
		t.Height = tk.Height >> 16
		t.Rotation = &Field[int32]{Value: matrixRotation(tk.Matrix), Source: child + ".matrix"}
	case "mdhd":
		var md mp4.Mdhd
		if err := unmarshalBox(payload, &md, child); err != nil {
			return err
		}
		p.track(child).Timescale = md.Timescale
	case "hdlr":
		var hd mp4.Hdlr
		if err := unmarshalBox(payload, &hd, child); err != nil {
			return err
		}
		t := p.track(child)
		switch string(hd.HandlerType[:]) {
		case "vide":
			t.Kind = KindVideo
		case "soun":
			t.Kind = KindAudio
		}
	case "stts":
		var st mp4.Stts
		if err := unmarshalBox(payload, &st, child); err != nil {
			return err
		}
		t := p.track(child)
		for _, e := range st.Entries {
			t.Timing = append(t.Timing, SampleTiming{Delta: e.SampleDelta, Count: e.SampleCount})
		}
	case "stsd":
		return p.stsd(b, payload, child)
	case "colr":
		var co mp4.Colr
		if err := unmarshalBox(payload, &co, child); err != nil {
			return err
		}
		p.track(child).AddColor(Field[string]{Value: nclxName(co), Source: child})
	case "crop":
		var cr CropBox
		if err := unmarshalBox(payload, &cr, child); err != nil {
			return err
		}
		p.track(child).Crop = &Field[Crop]{
			Value:  Crop{Top: cr.Top, Left: cr.Left, Bottom: cr.Bottom, Right: cr.Right},
			Source: child,
		}
	case "colx":
		var cx ColxBox
		if err := unmarshalBox(payload, &cx, child); err != nil {
			return err
		}
		p.track(child).AddColor(Field[string]{Value: klvString(cx.Color[:]), Source: child})
	case "layt":
		var la LaytBox
		if err := unmarshalBox(payload, &la, child); err != nil {
			return err
		}
		p.track(child).Layout = &Field[string]{Value: klvString(la.Layout[:]), Source: child}
	}
	return nil
}

// track returns (creating on demand) the track for a box path containing
// "trak[n]".
func (p *mp4Parser) track(path string) *TrackMeta {
	idx := 0
	if i := strings.Index(path, "trak["); i >= 0 {
		fmt.Sscanf(path[i:], "trak[%d]", &idx)
	}
	t, ok := p.tracks[idx]
	if !ok {
		t = &TrackMeta{File: p.file.Path, Format: "mp4"}
		p.tracks[idx] = t
		p.file.Tracks = append(p.file.Tracks, t)
	}
	return t
}

// stsd parses the sample description: fullbox header, entry count, then
// sample entry boxes (avc1 / mp4a) with their child boxes.
func (p *mp4Parser) stsd(b mp4Box, payload []byte, path string) error {
	if len(payload) < 8 {
		return model.New(model.CodeTruncated, path+".header", b.off, "truncated stsd header")
	}
	base := b.off + b.hdr + 8 // absolute offset of the first entry
	end := b.off + b.size
	off := base
	for off < end {
		e, err := p.header(off, end, path)
		if err != nil {
			return err
		}
		estart := e.off + e.hdr
		epath := fmt.Sprintf("%s.%s[0]", path, e.typ)
		switch e.typ {
		case "avc1":
			if e.size-e.hdr < 78 {
				return model.New(model.CodeTruncated, epath, e.off, "truncated visual sample entry")
			}
			t := p.track(path)
			t.Width = uint32(binary.BigEndian.Uint16(p.data[estart+24 : estart+26]))
			t.Height = uint32(binary.BigEndian.Uint16(p.data[estart+26 : estart+28]))
			if err := p.walk(estart+78, e.off+e.size, epath); err != nil {
				return err
			}
		case "mp4a":
			if e.size-e.hdr < 28 {
				return model.New(model.CodeTruncated, epath, e.off, "truncated audio sample entry")
			}
			t := p.track(path)
			rate := binary.BigEndian.Uint32(p.data[estart+24 : estart+28]) >> 16
			t.SampleRate = &Field[uint32]{Value: rate, Source: epath + ".sampleRate"}
			if err := p.walk(estart+28, e.off+e.size, epath); err != nil {
				return err
			}
		}
		off += e.size
	}
	return nil
}

// unmarshalBox decodes a leaf box payload via go-mp4.
func unmarshalBox(payload []byte, dst mp4.IBox, path string) error {
	if _, err := mp4.Unmarshal(bytes.NewReader(payload), uint64(len(payload)), dst, mp4.Context{}); err != nil {
		return model.New(model.CodeCorrupt, path, -1, "decode box: %v", err)
	}
	return nil
}

// nclxName maps an nclx color description to a short name.
func nclxName(c mp4.Colr) string {
	if c.ColourType != [4]byte{'n', 'c', 'l', 'x'} {
		return "unknown"
	}
	switch {
	case c.ColourPrimaries == 1 && c.TransferCharacteristics == 1 && c.MatrixCoefficients == 1:
		return "bt709"
	case c.ColourPrimaries == 9 && c.TransferCharacteristics == 16 && c.MatrixCoefficients == 9:
		return "bt2020"
	default:
		return fmt.Sprintf("nclx-%d-%d-%d", c.ColourPrimaries, c.TransferCharacteristics, c.MatrixCoefficients)
	}
}

// matrixRotation maps the tkhd display matrix to degrees clockwise.
func matrixRotation(m [9]int32) int32 {
	const one = 0x10000
	switch {
	case m[0] == 0 && m[1] == one && m[3] == -one && m[4] == 0:
		return 90
	case m[0] == -one && m[4] == -one:
		return 180
	case m[0] == 0 && m[1] == -one && m[3] == one && m[4] == 0:
		return 270
	default:
		return 0
	}
}
