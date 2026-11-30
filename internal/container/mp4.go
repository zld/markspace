// Package container reads and writes the constrained ISO BMFF layout this
// kernel supports: a progressive file with one moov holding one video trak.
//
// Boxes are walked by their on-disk offsets rather than through a generic
// visitor so that every reported fact carries the absolute byte position that
// produced it, and a truncated or overlapping box can be rejected at the first
// bad byte.
package container

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/abema/go-mp4"

	"media-check/internal/codec"
	"media-check/internal/fault"
)

// Limit bounds container work.
type Limit struct {
	MaxBytes  int64
	MaxTracks int
}

// DefaultLimit is used when fields are zero.
var DefaultLimit = Limit{MaxBytes: 1 << 30, MaxTracks: 16}

func (l Limit) normalized() Limit {
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultLimit.MaxBytes
	}
	if l.MaxTracks <= 0 {
		l.MaxTracks = DefaultLimit.MaxTracks
	}
	return l
}

// Sample is one sample placement in the media data.
type Sample struct {
	Index     int
	Offset    int64
	Size      int32
	Timestamp uint64 // in track timescale
	Duration  uint32
	Keyframe  bool
}

// Track is a media track.
type Track struct {
	Offset      int64 // byte offset of the trak box
	TrackID     uint32
	Handler     string
	Codec       codec.Kind
	SampleEntry string
	CodecKnown  bool
	Width       uint32
	Height      uint32
	Timescale   uint32
	Duration    uint64
	NALLength   int // 1..4; 0 for AV1
	Samples     []Sample
	ParamSets   map[uint8][][]byte // codec-specific parameter sets from the sample entry
}

// File is a parsed container.
type File struct {
	MajorBrand string
	Timescale  uint32
	Duration   uint64
	Tracks     []Track
	MoovOffset int64
	MdatOffset int64
}

// VideoTrack returns the first video handler track with a supported codec.
func (f *File) VideoTrack() (Track, bool) {
	for _, t := range f.Tracks {
		if t.Handler == "vide" && t.CodecKnown {
			return t, true
		}
	}
	return Track{}, false
}

// ParseFile opens path and parses it.
func ParseFile(path string, limit Limit) (*File, error) {
	limit = limit.normalized()
	f, err := os.Open(path)
	if err != nil {
		return nil, fault.Wrap(fault.CodeContainerUnreadable, fault.OffsetUnknown, err, "open %s", path)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fault.Wrap(fault.CodeContainerUnreadable, fault.OffsetUnknown, err, "stat %s", path)
	}
	if info.Size() > limit.MaxBytes {
		return nil, fault.New(fault.CodeContainerOversize, limit.MaxBytes,
			"container is %d bytes, limit is %d; first byte past the limit is at %d",
			info.Size(), limit.MaxBytes, limit.MaxBytes)
	}
	return Parse(f, limit)
}

// boxRef is a box header located by offset.
type boxRef struct {
	off    int64
	size   int64
	hdr    int64
	typ    mp4.BoxType
	parent int64
	extend bool
}

func (b boxRef) payload() int64 { return b.off + b.hdr }
func (b boxRef) end() int64     { return b.off + b.size }

// listBoxes enumerates the direct children of [start,end).
func listBoxes(r io.ReadSeeker, start, end int64, parent int64) ([]boxRef, error) {
	var out []boxRef
	pos := start
	for pos < end {
		if end-pos < 8 {
			return nil, fault.New(fault.CodeContainerTruncated, pos,
				"%d stray bytes before end of parent at %d", end-pos, end)
		}
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return nil, fault.Wrap(fault.CodeContainerUnreadable, pos, err, "seek")
		}
		bi, err := mp4.ReadBoxInfo(r)
		if err != nil {
			code := fault.CodeContainerUnreadable
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				code = fault.CodeContainerTruncated
			}
			return nil, fault.Wrap(code, pos, err, "read box header")
		}
		size := int64(bi.Size)
		hdr := int64(bi.HeaderSize)
		if size < hdr || size == 0 {
			return nil, fault.New(fault.CodeContainerBadBox, pos, "box %s has size %d", bi.Type, size)
		}
		if pos+size > end {
			return nil, fault.New(fault.CodeContainerTruncated, pos,
				"box %s size %d runs past parent end %d", bi.Type, size, end)
		}
		out = append(out, boxRef{off: pos, size: size, hdr: hdr, typ: bi.Type, parent: parent, extend: bi.ExtendToEOF})
		pos += size
	}
	return out, nil
}

func childBoxInfo(b boxRef) mp4.BoxInfo {
	return mp4.BoxInfo{Offset: uint64(b.off), Size: uint64(b.size),
		HeaderSize: uint64(b.hdr), Type: b.typ}
}

// readBox unmarshals a box payload into dst.
func readBox(r io.ReadSeeker, b boxRef, dst mp4.IBox) error {
	bi := childBoxInfo(b)
	if _, err := bi.SeekToPayload(r); err != nil {
		return fault.Wrap(fault.CodeContainerUnreadable, b.off, err, "seek to %s payload", b.typ)
	}
	if _, err := mp4.Unmarshal(r, bi.Size-bi.HeaderSize, dst, mp4.Context{}); err != nil {
		return fault.Wrap(fault.CodeContainerBadBox, b.off, err, "decode %s", b.typ)
	}
	return nil
}

// Parse reads a container from r.
func Parse(r io.ReadSeeker, limit Limit) (*File, error) {
	limit = limit.normalized()
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, fault.Wrap(fault.CodeContainerUnreadable, fault.OffsetUnknown, err, "seek end")
	}
	if size > limit.MaxBytes {
		return nil, fault.New(fault.CodeContainerOversize, limit.MaxBytes,
			"container is %d bytes, limit is %d; first byte past the limit is at %d",
			size, limit.MaxBytes, limit.MaxBytes)
	}
	top, err := listBoxes(r, 0, size, -1)
	if err != nil {
		return nil, err
	}
	file := &File{MoovOffset: -1, MdatOffset: -1}
	var moov *boxRef
	for i := range top {
		switch top[i].typ {
		case mp4.BoxTypeFtyp():
			var ftyp mp4.Ftyp
			if err := readBox(r, top[i], &ftyp); err != nil {
				return nil, err
			}
			file.MajorBrand = string(ftyp.MajorBrand[:])
			if file.MajorBrand == "" {
				return nil, fault.New(fault.CodeContainerBadBox, top[i].off, "ftyp has no major brand")
			}
		case mp4.BoxTypeMoov():
			if moov != nil {
				return nil, fault.New(fault.CodeContainerBadBox, top[i].off, "duplicate moov")
			}
			moov = &top[i]
			file.MoovOffset = top[i].off
		case mp4.BoxTypeMdat():
			file.MdatOffset = top[i].off
		}
	}
	if moov == nil {
		return nil, fault.New(fault.CodeContainerMissingBox, fault.OffsetUnknown, "no moov box")
	}
	kids, err := listBoxes(r, moov.payload(), moov.end(), moov.off)
	if err != nil {
		return nil, err
	}
	var mvhd mp4.Mvhd
	haveMvhd := false
	var traks []boxRef
	for _, k := range kids {
		switch k.typ {
		case mp4.BoxTypeMvhd():
			if err := readBox(r, k, &mvhd); err != nil {
				return nil, err
			}
			haveMvhd = true
		case mp4.BoxTypeTrak():
			traks = append(traks, k)
		}
	}
	if !haveMvhd {
		return nil, fault.New(fault.CodeContainerMissingBox, moov.off, "moov has no mvhd")
	}
	file.Timescale = mvhd.Timescale
	file.Duration = mvhd.GetDuration()
	if file.Timescale == 0 {
		return nil, fault.New(fault.CodeTrackBadTimescale, moov.off, "movie timescale is zero")
	}
	if len(traks) == 0 {
		return nil, fault.New(fault.CodeTrackMissing, moov.off, "moov has no trak")
	}
	if len(traks) > limit.MaxTracks {
		return nil, fault.New(fault.CodeTrackTooMany, traks[limit.MaxTracks].off,
			"%d tracks exceed limit %d", len(traks), limit.MaxTracks)
	}
	for _, t := range traks {
		track, err := parseTrak(r, t)
		if err != nil {
			return nil, err
		}
		file.Tracks = append(file.Tracks, *track)
	}
	return file, nil
}

func parseTrak(r io.ReadSeeker, trak boxRef) (*Track, error) {
	tr := &Track{Offset: trak.off, ParamSets: map[uint8][][]byte{}}
	kids, err := listBoxes(r, trak.payload(), trak.end(), trak.off)
	if err != nil {
		return nil, err
	}
	haveTkhd := false
	for _, k := range kids {
		switch k.typ {
		case mp4.BoxTypeTkhd():
			var tkhd mp4.Tkhd
			if err := readBox(r, k, &tkhd); err != nil {
				return nil, err
			}
			tr.TrackID = tkhd.TrackID
			tr.Width = tkhd.Width >> 16
			tr.Height = tkhd.Height >> 16
			haveTkhd = true
		case mp4.BoxTypeMdia():
			if err := parseMdia(r, k, tr); err != nil {
				return nil, err
			}
		}
	}
	if !haveTkhd {
		return nil, fault.New(fault.CodeContainerMissingBox, trak.off, "trak has no tkhd")
	}
	if tr.TrackID == 0 {
		return nil, fault.New(fault.CodeContainerBadBox, trak.off, "track id is zero")
	}
	return tr, nil
}

func parseMdia(r io.ReadSeeker, mdia boxRef, tr *Track) error {
	kids, err := listBoxes(r, mdia.payload(), mdia.end(), mdia.off)
	if err != nil {
		return err
	}
	haveMdhd := false
	for _, k := range kids {
		switch k.typ {
		case mp4.BoxTypeMdhd():
			var mdhd mp4.Mdhd
			if err := readBox(r, k, &mdhd); err != nil {
				return err
			}
			tr.Timescale = mdhd.Timescale
			tr.Duration = mdhd.GetDuration()
			haveMdhd = true
		case mp4.BoxTypeHdlr():
			var hdlr mp4.Hdlr
			if err := readBox(r, k, &hdlr); err != nil {
				return err
			}
			tr.Handler = string(hdlr.HandlerType[:])
		case mp4.BoxTypeMinf():
			if err := parseMinf(r, k, tr); err != nil {
				return err
			}
		}
	}
	if !haveMdhd {
		return fault.New(fault.CodeContainerMissingBox, mdia.off, "mdia has no mdhd")
	}
	if tr.Timescale == 0 {
		return fault.New(fault.CodeTrackBadTimescale, mdia.off, "track %d timescale is zero", tr.TrackID)
	}
	return nil
}

func parseMinf(r io.ReadSeeker, minf boxRef, tr *Track) error {
	kids, err := listBoxes(r, minf.payload(), minf.end(), minf.off)
	if err != nil {
		return err
	}
	for _, k := range kids {
		if k.typ == mp4.BoxTypeStbl() {
			return parseStbl(r, k, tr)
		}
	}
	return fault.New(fault.CodeContainerMissingBox, minf.off, "minf has no stbl")
}

func parseStbl(r io.ReadSeeker, stbl boxRef, tr *Track) error {
	kids, err := listBoxes(r, stbl.payload(), stbl.end(), stbl.off)
	if err != nil {
		return err
	}
	var stts *mp4.Stts
	var stsc *mp4.Stsc
	var stsz *mp4.Stsz
	var stss *mp4.Stss
	var stco *mp4.Stco
	var co64 *mp4.Co64
	var stblOff = stbl.off
	for _, k := range kids {
		switch k.typ {
		case mp4.BoxTypeStsd():
			if err := parseStsd(r, k, tr); err != nil {
				return err
			}
		case mp4.BoxTypeStts():
			stts = &mp4.Stts{}
			if err := readBox(r, k, stts); err != nil {
				return err
			}
		case mp4.BoxTypeStsc():
			stsc = &mp4.Stsc{}
			if err := readBox(r, k, stsc); err != nil {
				return err
			}
		case mp4.BoxTypeStsz():
			stsz = &mp4.Stsz{}
			if err := readBox(r, k, stsz); err != nil {
				return err
			}
		case mp4.BoxTypeStss():
			stss = &mp4.Stss{}
			if err := readBox(r, k, stss); err != nil {
				return err
			}
		case mp4.BoxTypeStco():
			stco = &mp4.Stco{}
			if err := readBox(r, k, stco); err != nil {
				return err
			}
		case mp4.BoxTypeCo64():
			co64 = &mp4.Co64{}
			if err := readBox(r, k, co64); err != nil {
				return err
			}
		}
	}
	if tr.SampleEntry == "" {
		return fault.New(fault.CodeContainerMissingBox, stblOff, "stbl has no stsd")
	}
	if !tr.CodecKnown {
		// Nothing else in this track can be validated, and its media data is
		// irrelevant to the video pipeline.
		return nil
	}
	if stts == nil || stsc == nil || stsz == nil {
		return fault.New(fault.CodeContainerMissingBox, stblOff, "stbl needs stts, stsc and stsz")
	}
	if stco == nil && co64 == nil {
		return fault.New(fault.CodeContainerMissingBox, stblOff, "stbl has no chunk offsets")
	}
	samples, err := buildSamples(stts, stsc, stsz, stss, stco, co64, stblOff)
	if err != nil {
		return err
	}
	tr.Samples = samples
	return nil
}

func parseStsd(r io.ReadSeeker, stsd boxRef, tr *Track) error {
	kids, err := listBoxes(r, stsd.payload()+8, stsd.end(), stsd.off)
	if err != nil {
		return err
	}
	for _, k := range kids {
		name := k.typ.String()
		if tr.SampleEntry == "" {
			tr.SampleEntry = name
		}
		switch name {
		case "avc1", "hvc1", "hev1", "av01":
			tr.SampleEntry = name
			tr.CodecKnown = true
			switch name {
			case "avc1":
				tr.Codec = codec.H264
			case "hvc1", "hev1":
				tr.Codec = codec.H265
			case "av01":
				tr.Codec = codec.AV1
			}
			// Walk the fixed visual header to reach child boxes.
			var se mp4.VisualSampleEntry
			se.SetType(k.typ)
			bi := childBoxInfo(k)
			if _, err := bi.SeekToPayload(r); err != nil {
				return fault.Wrap(fault.CodeContainerUnreadable, k.off, err, "seek sample entry")
			}
			n, err := mp4.Unmarshal(r, bi.Size-bi.HeaderSize, &se, mp4.Context{})
			if err != nil {
				return fault.Wrap(fault.CodeContainerBadBox, k.off, err, "decode %s", name)
			}
			childStart := k.payload() + int64(n)
			children, err := listBoxes(r, childStart, k.end(), k.off)
			if err != nil {
				return err
			}
			for _, c := range children {
				if err := parseConfigBox(r, c, tr); err != nil {
					return err
				}
			}
			return nil
		}
	}
	// Unsupported sample entries (audio, subtitles, unknown codecs) are
	// tolerated: only a video track with a supported entry is required.
	return nil
}

func parseConfigBox(r io.ReadSeeker, b boxRef, tr *Track) error {
	switch b.typ {
	case mp4.BoxTypeAvcC():
		avcc := &mp4.AVCDecoderConfiguration{AnyTypeBox: mp4.AnyTypeBox{Type: b.typ}}
		if err := readBox(r, b, avcc); err != nil {
			return err
		}
		tr.NALLength = int(avcc.LengthSizeMinusOne) + 1
		for _, ps := range avcc.SequenceParameterSets {
			tr.ParamSets[7] = append(tr.ParamSets[7], cloneBytes(ps.NALUnit))
		}
		for _, ps := range avcc.PictureParameterSets {
			tr.ParamSets[8] = append(tr.ParamSets[8], cloneBytes(ps.NALUnit))
		}
	case mp4.BoxTypeHvcC():
		var hvcc mp4.HvcC
		if err := readBox(r, b, &hvcc); err != nil {
			return err
		}
		tr.NALLength = int(hvcc.LengthSizeMinusOne) + 1
		for _, arr := range hvcc.NaluArrays {
			for _, nalu := range arr.Nalus {
				tr.ParamSets[arr.NaluType] = append(tr.ParamSets[arr.NaluType], cloneBytes(nalu.NALUnit))
			}
		}
	case mp4.BoxTypeAv1C():
		av1c := &mp4.Av1C{}
		if err := readBox(r, b, av1c); err != nil {
			return err
		}
		tr.ParamSets[0] = append(tr.ParamSets[0], cloneBytes(av1c.ConfigOBUs))
	}
	return nil
}

func cloneBytes(b []byte) []byte {
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func buildSamples(stts *mp4.Stts, stsc *mp4.Stsc, stsz *mp4.Stsz,
	stss *mp4.Stss, stco *mp4.Stco, co64 *mp4.Co64, stblOff int64) ([]Sample, error) {
	count := int(stsz.SampleCount)
	samples := make([]Sample, count)
	var chunkOffsets []uint64
	if stco != nil {
		for _, o := range stco.ChunkOffset {
			chunkOffsets = append(chunkOffsets, uint64(o))
		}
	} else {
		chunkOffsets = co64.ChunkOffset
	}
	if len(chunkOffsets) == 0 && count > 0 {
		return nil, fault.New(fault.CodeContainerBadBox, stblOff, "no chunk offsets for %d samples", count)
	}
	key := make(map[int]bool)
	if stss != nil {
		for _, n := range stss.SampleNumber {
			if n == 0 || int(n) > count {
				return nil, fault.New(fault.CodeContainerBadBox, stblOff,
					"stss sample number %d out of range 1..%d", n, count)
			}
			key[int(n)-1] = true
		}
	}
	if len(stsc.Entries) == 0 && count > 0 {
		return nil, fault.New(fault.CodeContainerBadBox, stblOff, "stsc has no entries")
	}
	sampleIdx := 0
	for ci, chunkOff := range chunkOffsets {
		chunkNum := uint32(ci + 1)
		var per uint32
		for ri := len(stsc.Entries) - 1; ri >= 0; ri-- {
			if stsc.Entries[ri].FirstChunk <= chunkNum {
				per = stsc.Entries[ri].SamplesPerChunk
				break
			}
		}
		cur := int64(chunkOff)
		for s := uint32(0); s < per && sampleIdx < count; s++ {
			var size uint32
			if stsz.SampleSize != 0 {
				size = stsz.SampleSize
			} else {
				size = stsz.EntrySize[sampleIdx]
			}
			samples[sampleIdx] = Sample{
				Index: sampleIdx, Offset: cur, Size: int32(size),
				Keyframe: stss == nil || key[sampleIdx],
			}
			cur += int64(size)
			sampleIdx++
		}
	}
	if sampleIdx != count {
		return nil, fault.New(fault.CodeContainerBadBox, stblOff,
			"chunk ranges cover %d of %d samples", sampleIdx, count)
	}
	var ts uint64
	si := 0
	for _, e := range stts.Entries {
		for i := uint32(0); i < e.SampleCount && si < count; i++ {
			samples[si].Timestamp = ts
			samples[si].Duration = e.SampleDelta
			ts += uint64(e.SampleDelta)
			si++
		}
	}
	if si != count {
		return nil, fault.New(fault.CodeContainerBadBox, stblOff,
			"stts covers %d of %d samples", si, count)
	}
	return samples, nil
}

// Describe formats a one-line track summary.
func (t Track) Describe() string {
	return fmt.Sprintf("track=%d handler=%s entry=%s codec=%v %dx%d timescale=%d samples=%d",
		t.TrackID, t.Handler, t.SampleEntry, t.Codec, t.Width, t.Height, t.Timescale, len(t.Samples))
}

// ReadRange reads a byte range out of a container.
func ReadRange(r io.ReaderAt, off, size int64) ([]byte, error) {
	if off < 0 || size < 0 {
		return nil, fault.New(fault.CodeContainerTruncated, off, "negative range")
	}
	buf := make([]byte, size)
	if _, err := r.ReadAt(buf, off); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fault.New(fault.CodeContainerTruncated, off,
				"range [%d,%d) runs past end of file", off, off+size)
		}
		return nil, fault.Wrap(fault.CodeContainerUnreadable, off, err, "read range")
	}
	return buf, nil
}
