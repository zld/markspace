package demux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	mp4 "github.com/abema/go-mp4"

	"mediacross/internal/report"
)

// maxMetadataBox bounds the memory used for a single non-media box. Sample
// tables for very long recordings are the largest metadata consumers; beyond
// this limit the input is rejected instead of cached without bound.
const maxMetadataBox = 32 << 20

// Open reads the container at path and demuxes it. The declared format comes
// from the manifest; the file is verified against it and never sniffed into a
// different parser.
func Open(path, sourceID string, declared Format, opts Options) (*Asset, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, report.New(report.StageDemux, report.ClassInputMissing,
				"input file does not exist").WithSource(sourceID).Wrap(err)
		}
		return nil, report.New(report.StageDemux, report.ClassIO,
			"cannot open input").WithSource(sourceID).Wrap(err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, report.New(report.StageDemux, report.ClassIO,
			"cannot stat input").WithSource(sourceID).Wrap(err)
	}
	return OpenReaderAt(f, st.Size(), sourceID, declared, opts)
}

// OpenReaderAt demuxes from a random-access reader of known size. It is the
// entry point used by tests and by the RTP-to-TS path.
func OpenReaderAt(r io.ReaderAt, size int64, sourceID string, declared Format, opts Options) (*Asset, error) {
	opts = opts.withDefaults()
	closer, _ := r.(io.Closer)
	sec := io.NewSectionReader(r, 0, size)
	var asset *Asset
	var err error
	switch declared {
	case FormatMP4, FormatMOV:
		asset, err = demuxMP4(sec, r, size, sourceID, declared, opts)
	case FormatTS:
		asset, err = demuxTS(sec, r, size, sourceID, declared, opts)
	case FormatRTPTS:
		asset, err = demuxRTP(sec, r, size, sourceID, declared, opts)
	default:
		err = report.New(report.StageManifest, report.ClassUnsupportedFormat,
			"format %q is not supported", declared).WithSource(sourceID)
	}
	if err != nil {
		if closer != nil {
			closer.Close()
		}
		return nil, err
	}
	asset.closer = closer
	return asset, nil
}

// boxVisitor receives each box in document order. Descend requests recursion
// into the box payload.
type boxVisitor func(bi *mp4.BoxInfo, path []string) (descend bool, err error)

// walkBoxes iterates the boxes in [start,end) using go-mp4's box header
// reader. Every header failure is located at the offset where iteration
// stopped, which is what makes a truncated container traceable.
func walkBoxes(r io.ReadSeeker, start, end uint64, sourceID string, path []string, v boxVisitor) error {
	off := start
	for off+mp4.SmallHeaderSize <= end {
		if _, err := r.Seek(int64(off), io.SeekStart); err != nil {
			return report.New(report.StageDemux, report.ClassIO,
				"cannot seek to box header").WithSource(sourceID).WithInputOffset(int64(off)).Wrap(err)
		}
		bi, err := mp4.ReadBoxInfo(r)
		if err != nil {
			return report.New(report.StageDemux, report.ClassTruncated,
				"cannot read box header: %v", err).
				WithSource(sourceID).WithInputOffset(int64(off))
		}
		if bi.Size < bi.HeaderSize || bi.Offset+bi.Size > end {
			return report.New(report.StageDemux, report.ClassTruncated,
				"box %q declares %d bytes at offset %d but the enclosing box ends at %d",
				bi.Type.String(), bi.Size, bi.Offset, end).
				WithSource(sourceID).WithInputOffset(int64(bi.Offset)).
				WithDetail("declared_end=%d container_end=%d", bi.Offset+bi.Size, end)
		}
		typ := bi.Type.String()
		descend, err := v(bi, path)
		if err != nil {
			return err
		}
		if descend {
			childStart := bi.Offset + bi.HeaderSize
			if bi.Type == mp4.BoxTypeStsd() {
				// stsd carries a full-box header and an entry count before its
				// children, so the generic walker cannot descend it directly.
				if err := walkSampleEntries(r, bi, sourceID, append(path, typ), v); err != nil {
					return err
				}
			} else if err := walkBoxes(r, childStart, bi.Offset+bi.Size, sourceID, append(path, typ), v); err != nil {
				return err
			}
		}
		off = bi.Offset + bi.Size
	}
	if off != end {
		return report.New(report.StageDemux, report.ClassTruncated,
			"%d trailing bytes are not a complete box", end-off).
			WithSource(sourceID).WithInputOffset(int64(off))
	}
	return nil
}

// walkSampleEntries iterates the sample entry boxes of an stsd payload, which
// begins with a full-box header and a 32-bit entry count.
func walkSampleEntries(r io.ReadSeeker, stsd *mp4.BoxInfo, sourceID string, path []string, v boxVisitor) error {
	if _, err := stsd.SeekToPayload(r); err != nil {
		return report.New(report.StageDemux, report.ClassTruncated,
			"cannot seek to stsd payload").WithSource(sourceID).WithInputOffset(int64(stsd.Offset)).Wrap(err)
	}
	var head [8]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return report.New(report.StageDemux, report.ClassTruncated,
			"stsd header is truncated").WithSource(sourceID).WithInputOffset(int64(stsd.Offset)).Wrap(err)
	}
	count := binary.BigEndian.Uint32(head[4:])
	off := stsd.Offset + stsd.HeaderSize + 8
	end := stsd.Offset + stsd.Size
	for i := uint32(0); i < count; i++ {
		if off+mp4.SmallHeaderSize > end {
			return report.New(report.StageDemux, report.ClassTruncated,
				"stsd declares %d entries but entry %d is truncated", count, i).
				WithSource(sourceID).WithInputOffset(int64(off))
		}
		if _, err := r.Seek(int64(off), io.SeekStart); err != nil {
			return report.WrapFault(report.StageDemux, report.ClassIO, err).WithSource(sourceID)
		}
		bi, err := mp4.ReadBoxInfo(r)
		if err != nil {
			return report.New(report.StageDemux, report.ClassTruncated,
				"cannot read stsd entry %d", i).WithSource(sourceID).WithInputOffset(int64(off)).Wrap(err)
		}
		if bi.Offset+bi.Size > end {
			return report.New(report.StageDemux, report.ClassTruncated,
				"stsd entry %d extends past stsd", i).WithSource(sourceID).WithInputOffset(int64(bi.Offset))
		}
		if _, err := v(bi, path); err != nil {
			return err
		}
		off = bi.Offset + bi.Size
	}
	return nil
}

// containerTypes lists boxes whose payload is a sequence of child boxes.
var containerTypes = map[string]bool{
	"moov": true, "trak": true, "edts": true, "mdia": true, "minf": true,
	"stbl": true, "dinf": true, "mvex": true, "moof": true, "traf": true,
	"stsd": true,
}

// readBoxPayload reads a bounded payload and unmarshals it.
func readBoxPayload(r io.ReaderAt, bi *mp4.BoxInfo, dst mp4.IBox, ctx mp4.Context, sourceID string) error {
	payload := bi.Size - bi.HeaderSize
	if payload > maxMetadataBox {
		return report.New(report.StageDemux, report.ClassSampleTooLarge,
			"metadata box %q is %d bytes, above the %d byte limit",
			bi.Type.String(), payload, maxMetadataBox).
			WithSource(sourceID).WithInputOffset(int64(bi.Offset))
	}
	buf := make([]byte, payload)
	if _, err := io.ReadFull(io.NewSectionReader(r, int64(bi.Offset+bi.HeaderSize), int64(payload)), buf); err != nil {
		return report.New(report.StageDemux, report.ClassTruncated,
			"metadata box %q is truncated", bi.Type.String()).
			WithSource(sourceID).WithInputOffset(int64(bi.Offset)).Wrap(err)
	}
	if _, err := mp4.Unmarshal(newSliceReadSeeker(buf), uint64(len(buf)), dst, ctx); err != nil {
		return report.New(report.StageDemux, report.ClassSampleTable,
			"cannot parse box %q: %v", bi.Type.String(), err).
			WithSource(sourceID).WithInputOffset(int64(bi.Offset))
	}
	return nil
}

// sliceReadSeeker adapts a byte slice to mp4.Unmarshal without copying.
type sliceReadSeeker struct {
	b []byte
	i int64
}

func newSliceReadSeeker(b []byte) *sliceReadSeeker { return &sliceReadSeeker{b: b} }

func (s *sliceReadSeeker) Read(p []byte) (int, error) {
	if s.i >= int64(len(s.b)) {
		return 0, io.EOF
	}
	n := copy(p, s.b[s.i:])
	s.i += int64(n)
	return n, nil
}

func (s *sliceReadSeeker) Seek(off int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = off
	case io.SeekCurrent:
		abs = s.i + off
	case io.SeekEnd:
		abs = int64(len(s.b)) + off
	default:
		return 0, fmt.Errorf("invalid whence %d", whence)
	}
	if abs < 0 {
		return 0, fmt.Errorf("negative position")
	}
	s.i = abs
	return abs, nil
}

type trackBuilder struct {
	tkhd *mp4.Tkhd
	mdhd *mp4.Mdhd
	hdlr *mp4.Hdlr
	elst *mp4.Elst
	stsd *mp4.Stsd
	stts *mp4.Stts
	ctts *mp4.Ctts
	stsc *mp4.Stsc
	stsz *mp4.Stsz
	stco *mp4.Stco
	co64 *mp4.Co64
	stss *mp4.Stss

	entry     *sampleEntry
	fileSize  int64
	trackPath []string
}

type sampleEntry struct {
	fourcc string
	raw    []byte
	offset int64
}

func demuxMP4(sec *io.SectionReader, ra io.ReaderAt, size int64, sourceID string, declared Format, opts Options) (*Asset, error) {
	if size < 8 {
		return nil, report.New(report.StageDemux, report.ClassTruncated,
			"input is %d bytes, too short for an MP4 box header", size).
			WithSource(sourceID).WithInputOffset(0)
	}
	asset := &Asset{
		SourceID: sourceID,
		Format:   declared,
		Declared: declared,
		ra:       ra,
		size:     size,
		opts:     opts,
	}
	var mvhd *mp4.Mvhd
	brand := ""
	var builders []*trackBuilder
	var current *trackBuilder

	err := walkBoxes(sec, 0, uint64(size), sourceID, nil, func(bi *mp4.BoxInfo, path []string) (bool, error) {
		typ := bi.Type.String()
		// Track membership is determined by the path, not by document order, so
		// a manifest mapping can never be shifted by a re-ordered file.
		if len(path) >= 2 && path[0] == "moov" && path[1] == "trak" {
			if current == nil {
				current = &trackBuilder{fileSize: size}
				builders = append(builders, current)
			}
		} else if typ == "trak" {
			current = nil
		}
		switch {
		case typ == "ftyp":
			var ftyp mp4.Ftyp
			if err := readBoxPayload(ra, bi, &ftyp, mp4.Context{}, sourceID); err != nil {
				return false, err
			}
			brand = FourCC(ftyp.MajorBrand[:])
		case typ == "mvhd":
			var box mp4.Mvhd
			if err := readBoxPayload(ra, bi, &box, mp4.Context{}, sourceID); err != nil {
				return false, err
			}
			mvhd = &box
		case containerTypes[typ]:
			return true, nil
		case current != nil:
			return false, current.absorb(typ, bi, sec, sourceID)
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	if mvhd == nil {
		return nil, report.New(report.StageDemux, report.ClassMissingTrack,
			"no moov/mvhd box found").WithSource(sourceID)
	}
	asset.Brand = brand
	if mvhd.Timescale == 0 {
		return nil, report.New(report.StageDemux, report.ClassInvalidTimestamp,
			"movie timescale is zero").WithSource(sourceID)
	}
	asset.MovieTimescale = mvhd.Timescale
	if len(builders) == 0 {
		return nil, report.New(report.StageDemux, report.ClassMissingTrack,
			"moov contains no trak boxes").WithSource(sourceID)
	}
	seen := map[uint32]bool{}
	for _, b := range builders {
		track, err := b.build(sourceID, mvhd.Timescale)
		if err != nil {
			return nil, err
		}
		if seen[track.ID] {
			return nil, report.New(report.StageDemux, report.ClassSampleTable,
				"duplicate track id %d", track.ID).WithSource(sourceID).WithTrack(track.ID)
		}
		seen[track.ID] = true
		asset.Tracks = append(asset.Tracks, track)
	}
	return asset, nil
}

func (b *trackBuilder) absorb(typ string, bi *mp4.BoxInfo, ra io.ReaderAt, sourceID string) error {
	ctx := mp4.Context{}
	switch typ {
	case "tkhd":
		var box mp4.Tkhd
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.tkhd = &box
	case "mdhd":
		var box mp4.Mdhd
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.mdhd = &box
	case "hdlr":
		var box mp4.Hdlr
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.hdlr = &box
	case "elst":
		var box mp4.Elst
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.elst = &box
	case "stsd":
		var box mp4.Stsd
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.stsd = &box
	case "stts":
		var box mp4.Stts
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.stts = &box
	case "ctts":
		var box mp4.Ctts
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.ctts = &box
	case "stsc":
		var box mp4.Stsc
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.stsc = &box
	case "stsz":
		var box mp4.Stsz
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.stsz = &box
	case "stco":
		var box mp4.Stco
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.stco = &box
	case "co64":
		var box mp4.Co64
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.co64 = &box
	case "stss":
		var box mp4.Stss
		if err := readBoxPayload(ra, bi, &box, ctx, sourceID); err != nil {
			return err
		}
		b.stss = &box
	default:
		if isSampleEntry(typ) && b.entry == nil {
			if bi.Size > maxMetadataBox {
				return report.New(report.StageDemux, report.ClassSampleTooLarge,
					"sample entry is %d bytes", bi.Size).WithSource(sourceID).WithInputOffset(int64(bi.Offset))
			}
			raw := make([]byte, bi.Size)
			if _, err := io.ReadFull(io.NewSectionReader(ra, int64(bi.Offset), int64(bi.Size)), raw); err != nil {
				return report.New(report.StageDemux, report.ClassTruncated,
					"sample entry %q is truncated", typ).WithSource(sourceID).WithInputOffset(int64(bi.Offset)).Wrap(err)
			}
			b.entry = &sampleEntry{fourcc: typ, raw: raw, offset: int64(bi.Offset)}
		}
	}
	return nil
}

func isSampleEntry(typ string) bool {
	switch typ {
	case "avc1", "avc3", "hvc1", "hev1", "mp4a", "mp4v", "encv", "enca", "ac-3", "ec-3", "vp09", "av01":
		return true
	}
	return false
}

func (b *trackBuilder) build(sourceID string, movieTimescale uint32) (*Track, error) {
	if b.tkhd == nil || b.mdhd == nil || b.hdlr == nil {
		return nil, report.New(report.StageDemux, report.ClassSampleTable,
			"trak is missing tkhd, mdhd or hdlr").WithSource(sourceID)
	}
	trackID := b.tkhd.TrackID
	handlerType := FourCC(b.hdlr.HandlerType[:])
	var kind Kind
	switch handlerType {
	case "vide":
		kind = KindVideo
	case "soun":
		kind = KindAudio
	default:
		return nil, report.New(report.StageDemux, report.ClassUnknownTrack,
			"track handler %q is not audio or video", handlerType).
			WithSource(sourceID).WithTrack(trackID)
	}
	if b.mdhd.Timescale == 0 {
		return nil, report.New(report.StageDemux, report.ClassInvalidTimestamp,
			"track timescale is zero").WithSource(sourceID).WithTrack(trackID)
	}
	if b.entry == nil {
		return nil, report.New(report.StageDemux, report.ClassSampleTable,
			"track has no sample description (stsd)").WithSource(sourceID).WithTrack(trackID)
	}
	codec, err := CodecForKind(b.entry.fourcc, kind)
	if err != nil {
		return nil, report.AsFault(err).WithSource(sourceID).WithTrack(trackID).
			WithInputOffset(b.entry.offset)
	}
	track := &Track{
		ID:             trackID,
		Kind:           kind,
		Codec:          codec.Name,
		Timescale:      b.mdhd.Timescale,
		Duration:       int64(b.mdhd.GetDuration()),
		SampleEntry:    b.entry.raw,
		MovieTimescale: movieTimescale,
		Width:          int(b.tkhd.GetWidthInt()),
		Height:         int(b.tkhd.GetHeightInt()),
	}
	if b.elst != nil {
		for i := 0; i < len(b.elst.Entries); i++ {
			track.Edits = append(track.Edits, Edit{
				Duration:  int64(b.elst.GetSegmentDuration(i)),
				MediaTime: b.elst.GetMediaTime(i),
				RateInt:   b.elst.Entries[i].MediaRateInteger,
				RateFrac:  b.elst.Entries[i].MediaRateFraction,
			})
		}
	}
	samples, err := b.buildSamples(track, sourceID)
	if err != nil {
		return nil, err
	}
	track.Samples = samples
	if track.Kind == KindAudio {
		track.Channels, track.SampleRate = audioParams(b.entry.raw)
	}
	return track, nil
}

func (b *trackBuilder) buildSamples(track *Track, sourceID string) ([]Sample, error) {
	fail := func(class report.Class, format string, args ...any) *report.Error {
		return report.New(report.StageDemux, class, format, args...).
			WithSource(sourceID).WithTrack(track.ID)
	}
	if b.stsz == nil || b.stsc == nil || (b.stco == nil && b.co64 == nil) || b.stts == nil {
		return nil, fail(report.ClassSampleTable, "track is missing a required sample table box")
	}
	count := int(b.stsz.SampleCount)
	sizes := make([]int64, count)
	if b.stsz.SampleSize != 0 {
		for i := range sizes {
			sizes[i] = int64(b.stsz.SampleSize)
		}
	} else {
		if len(b.stsz.EntrySize) != count {
			return nil, fail(report.ClassSampleTable,
				"stsz declares %d samples but lists %d sizes", count, len(b.stsz.EntrySize))
		}
		for i, s := range b.stsz.EntrySize {
			sizes[i] = int64(s)
		}
	}
	var chunkOffset []int64
	if b.stco != nil {
		for _, o := range b.stco.ChunkOffset {
			chunkOffset = append(chunkOffset, int64(o))
		}
	} else {
		for _, o := range b.co64.ChunkOffset {
			chunkOffset = append(chunkOffset, int64(o))
		}
	}
	entries := b.stsc.Entries
	if len(entries) == 0 && count > 0 {
		return nil, fail(report.ClassSampleTable, "stsc is empty but %d samples are declared", count)
	}
	for i := range entries {
		if entries[i].SamplesPerChunk == 0 {
			return nil, fail(report.ClassSampleTable, "stsc entry %d has zero samples per chunk", i)
		}
		if entries[i].FirstChunk == 0 {
			return nil, fail(report.ClassSampleTable, "stsc entry %d has first_chunk 0", i)
		}
		if i > 0 && entries[i].FirstChunk <= entries[i-1].FirstChunk {
			return nil, fail(report.ClassSampleTable, "stsc first_chunk values are not increasing")
		}
	}
	durs := make([]int64, count)
	{
		n := 0
		for _, e := range b.stts.Entries {
			for k := uint32(0); k < e.SampleCount; k++ {
				if n >= count {
					return nil, fail(report.ClassSampleTable,
						"stts describes more samples than stsz (%d)", count)
				}
				durs[n] = int64(e.SampleDelta)
				n++
			}
		}
		if n != count {
			return nil, fail(report.ClassSampleTable,
				"stts describes %d samples but stsz declares %d", n, count)
		}
	}
	ctts := make([]int64, count)
	if b.ctts != nil {
		n := 0
		entryIdx := 0
		for n < count {
			if entryIdx >= len(b.ctts.Entries) {
				return nil, fail(report.ClassSampleTable,
					"ctts describes %d samples but stsz declares %d", n, count)
			}
			e := b.ctts.Entries[entryIdx]
			for k := uint32(0); k < e.SampleCount && n < count; k++ {
				ctts[n] = b.ctts.GetSampleOffset(entryIdx)
				n++
			}
			entryIdx++
		}
	}
	syncSet := map[int]bool{}
	if b.stss != nil {
		for _, sn := range b.stss.SampleNumber {
			if sn == 0 || int(sn) > count {
				return nil, fail(report.ClassSampleTable,
					"stss references sample %d outside 1..%d", sn, count)
			}
			syncSet[int(sn)-1] = true
		}
	}

	samples := make([]Sample, 0, count)
	var dts int64
	chunkIdx := 0
	entryIdx := 0
	sampleNo := 0
	for sampleNo < count {
		if chunkIdx >= len(chunkOffset) {
			return nil, fail(report.ClassSampleTable,
				"chunk table ends after %d of %d samples", sampleNo, count)
		}
		for entryIdx+1 < len(entries) && int(entries[entryIdx+1].FirstChunk) <= chunkIdx+1 {
			entryIdx++
		}
		perChunk := int(entries[entryIdx].SamplesPerChunk)
		descIdx := entries[entryIdx].SampleDescriptionIndex
		off := chunkOffset[chunkIdx]
		remaining := perChunk
		if remaining > count-sampleNo {
			remaining = count - sampleNo
		}
		for k := 0; k < remaining; k++ {
			sz := sizes[sampleNo]
			if sz < 0 || off < 0 || off+sz > b.fileSize {
				return nil, fail(report.ClassTruncated,
					"sample %d at offset %d size %d extends past input end %d",
					sampleNo, off, sz, b.fileSize).
					WithInputOffset(off).WithSample(int64(sampleNo))
			}
			pts := dts + ctts[sampleNo]
			if pts < 0 {
				return nil, fail(report.ClassInvalidTimestamp,
					"sample %d has negative composition time %d", sampleNo, pts).
					WithSample(int64(sampleNo))
			}
			s := Sample{
				Index:     sampleNo,
				Offset:    off,
				Size:      sz,
				DTS:       dts,
				PTS:       pts,
				RawPTS:    pts,
				Duration:  durs[sampleNo],
				DescIndex: descIdx,
			}
			if b.stss == nil {
				s.Sync = true
			} else {
				s.Sync = syncSet[sampleNo]
			}
			samples = append(samples, s)
			dts += durs[sampleNo]
			off += sz
			sampleNo++
		}
		chunkIdx++
	}
	if chunkIdx < len(chunkOffset) {
		return nil, fail(report.ClassSampleTable,
			"sample table consumed %d of %d chunks", chunkIdx, len(chunkOffset))
	}
	return samples, nil
}

// audioParams extracts channel count and sample rate from an AudioSampleEntry.
// Layout: 8-byte box header, 6 reserved, 2 data-ref, then the QuickTime/ISO
// audio fields; channelcount is at +24 and the 16.16 samplerate at +32.
func audioParams(raw []byte) (channels, rate int) {
	if len(raw) < 36 {
		return 0, 0
	}
	channels = int(binary.BigEndian.Uint16(raw[24:26]))
	rate = int(binary.BigEndian.Uint32(raw[32:36]) >> 16)
	return channels, rate
}
