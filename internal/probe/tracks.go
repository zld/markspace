package probe

import (
	"io"

	"github.com/abema/go-mp4"

	"continuity/internal/fault"
)

// readMovie walks moov/mvhd and every trak, materializing samples.
func readMovie(r io.ReadSeeker, moov *mp4.BoxInfo, out *File) error {
	mvhdBoxes, err := mp4.ExtractBoxesWithPayload(r, moov, []mp4.BoxPath{
		{mp4.BoxTypeMvhd()},
	})
	if err != nil {
		return fault.New(fault.CodeBadContainer, "mvhd read failed: %v", err)
	}
	if len(mvhdBoxes) > 0 {
		mvhd := mvhdBoxes[0].Payload.(*mp4.Mvhd)
		out.MovieScale = mvhd.Timescale
		out.MovieDur = mvhd.GetDuration()
	}

	traks, err := mp4.ExtractBoxes(r, moov, []mp4.BoxPath{{mp4.BoxTypeTrak()}})
	if err != nil {
		return fault.New(fault.CodeBadContainer, "trak scan failed: %v", err)
	}
	if len(traks) == 0 {
		return loc(fault.CodeBadContainer, "", 0, int64(moov.Offset), "no trak boxes")
	}
	if len(traks) > MaxTracks {
		return loc(fault.CodeLimit, out.Path, 0, int64(moov.Offset),
			"track count %d exceeds limit %d", len(traks), MaxTracks)
	}
	for i, trakInfo := range traks {
		track, terr := readTrack(r, trakInfo, i+1)
		if terr != nil {
			return terr
		}
		out.Tracks = append(out.Tracks, track)
	}
	return nil
}

func readTrack(r io.ReadSeeker, trakInfo *mp4.BoxInfo, index int) (*Track, error) {
	paths := []mp4.BoxPath{
		{mp4.BoxTypeTkhd()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMdhd()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeHdlr()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStsd()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStco()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeCo64()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStts()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStsc()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStsz()},
	}
	boxes, err := mp4.ExtractBoxesWithPayload(r, trakInfo, paths)
	if err != nil {
		return nil, loc(fault.CodeBadContainer, "", index, int64(trakInfo.Offset),
			"sample table read failed: %v", err)
	}
	t := &Track{Index: index}
	var stts *mp4.Stts
	var stsc *mp4.Stsc
	var stsz *mp4.Stsz
	var stco *mp4.Stco
	var co64 *mp4.Co64
	var stsdInfo *mp4.BoxInfo
	for _, b := range boxes {
		switch b.Info.Type {
		case mp4.BoxTypeTkhd():
			tk := b.Payload.(*mp4.Tkhd)
			t.TrackID = tk.TrackID
		case mp4.BoxTypeMdhd():
			md := b.Payload.(*mp4.Mdhd)
			t.Timescale = md.Timescale
			t.Duration = md.GetDuration()
			t.MdhdOffset = int64(b.Info.Offset)
		case mp4.BoxTypeHdlr():
			hd := b.Payload.(*mp4.Hdlr)
			t.Handler = string(hd.HandlerType[:])
		case mp4.BoxTypeStsd():
			stsdInfo = &b.Info
		case mp4.BoxTypeStts():
			stts = b.Payload.(*mp4.Stts)
		case mp4.BoxTypeStsc():
			stsc = b.Payload.(*mp4.Stsc)
		case mp4.BoxTypeStsz():
			stsz = b.Payload.(*mp4.Stsz)
		case mp4.BoxTypeStco():
			stco = b.Payload.(*mp4.Stco)
		case mp4.BoxTypeCo64():
			co64 = b.Payload.(*mp4.Co64)
		}
	}
	if t.Timescale == 0 {
		return nil, loc(fault.CodeBadContainer, "", index, t.MdhdOffset,
			"track %d declares zero timescale", index)
	}
	if stsdInfo != nil {
		t.Codec = readCodec(r, trakInfo, stsdInfo)
	} else {
		t.Codec = "unknown"
	}
	if err := materializeSamples(r, trakInfo, t, index, stts, stsc, stsz, stco, co64); err != nil {
		return nil, err
	}
	if t.Duration == 0 {
		return nil, loc(fault.CodeZeroDuration, "", index, t.MdhdOffset,
			"track %d has zero mdhd duration", index)
	}
	return t, nil
}

// readCodec peeks the first child sample-entry type under stsd.
func readCodec(r io.ReadSeeker, trakInfo, stsdInfo *mp4.BoxInfo) string {
	// stsd payload layout: fullbox(4) + entry_count(4) then entries.
	if _, err := stsdInfo.SeekToPayload(r); err != nil {
		return "unknown"
	}
	head := make([]byte, 8)
	if _, err := io.ReadFull(r, head); err != nil {
		return "unknown"
	}
	typ := make([]byte, 4)
	if _, err := io.ReadFull(r, typ); err != nil {
		return "unknown"
	}
	return string(typ)
}

// materializeSamples expands stts/stsc/stsz/stco(+co64) into per-sample
// records and validates counts, ordering and payload bounds.
func materializeSamples(r io.ReadSeeker, trakInfo *mp4.BoxInfo, t *Track, index int,
	stts *mp4.Stts, stsc *mp4.Stsc, stsz *mp4.Stsz, stco *mp4.Stco, co64 *mp4.Co64) error {

	if stts == nil || stsc == nil || stsz == nil || (stco == nil && co64 == nil) {
		return loc(fault.CodeBadContainer, "", index, int64(trakInfo.Offset),
			"incomplete sample table (stts/stsc/stsz/stco)")
	}
	sizes, err := expandSizes(stsz, index)
	if err != nil {
		return err
	}
	deltas, err := expandDeltas(stts, len(sizes), index)
	if err != nil {
		return err
	}
	chunks, err := expandChunks(stsc, len(sizes), index)
	if err != nil {
		return err
	}
	offsets, err := readOffsets(stco, co64, len(chunks), index)
	if err != nil {
		return err
	}

	if len(t.Samples) != 0 || len(sizes) > MaxSamples {
		return loc(fault.CodeLimit, "", index, int64(trakInfo.Offset),
			"sample count %d exceeds limit %d", len(sizes), MaxSamples)
	}

	var decodeTime int64
	sampleIdx := 0
	for chunkIdx, perChunk := range chunks {
		base := offsets[chunkIdx]
		if base < 0 {
			return loc(fault.CodeBadContainer, "", index, 0,
				"chunk %d offset out of range", chunkIdx)
		}
		cursor := base
		for k := 0; k < perChunk; k++ {
			sz := sizes[sampleIdx]
			if sz == 0 {
				return loc(fault.CodeTruncated, "", index, cursor,
					"sample %d has zero size", sampleIdx)
			}
			if sz > MaxSampleSize {
				return loc(fault.CodeLimit, "", index, cursor,
					"sample %d size %d exceeds limit %d", sampleIdx, sz, MaxSampleSize)
			}
			if deltas[sampleIdx] <= 0 {
				return loc(fault.CodeZeroDuration, "", index, cursor,
					"sample %d has non-positive delta %d", sampleIdx, deltas[sampleIdx])
			}
			t.Samples = append(t.Samples, Sample{
				Index:      sampleIdx,
				Size:       sz,
				Delta:      deltas[sampleIdx],
				DataOffset: cursor,
				DecodeTime: decodeTime,
			})
			cursor += sz
			decodeTime += deltas[sampleIdx]
			sampleIdx++
		}
	}
	return nil
}

func expandSizes(stsz *mp4.Stsz, track int) ([]int64, error) {
	n := int(stsz.SampleCount)
	if n > MaxSamples {
		return nil, loc(fault.CodeLimit, "", track, -1, "stsz count %d too large", n)
	}
	if stsz.SampleSize != 0 {
		out := make([]int64, n)
		for i := range out {
			out[i] = int64(stsz.SampleSize)
		}
		return out, nil
	}
	if len(stsz.EntrySize) != n {
		return nil, loc(fault.CodeBadContainer, "", track, -1,
			"stsz entry count mismatch: header=%d entries=%d", n, len(stsz.EntrySize))
	}
	out := make([]int64, n)
	for i, s := range stsz.EntrySize {
		out[i] = int64(s)
	}
	return out, nil
}

func expandDeltas(stts *mp4.Stts, sampleCount, track int) ([]int64, error) {
	out := make([]int64, 0, sampleCount)
	var running uint64
	for _, e := range stts.Entries {
		if e.SampleDelta == 0 {
			return nil, loc(fault.CodeZeroDuration, "", track, -1,
				"stts contains zero delta run of %d samples", e.SampleCount)
		}
		for k := uint32(0); k < e.SampleCount; k++ {
			running += uint64(e.SampleDelta)
			out = append(out, int64(e.SampleDelta))
		}
	}
	if len(out) != sampleCount {
		return nil, loc(fault.CodeBadContainer, "", track, -1,
			"stts expands to %d samples but stsz has %d", len(out), sampleCount)
	}
	return out, nil
}

// expandChunks returns the number of samples in each chunk.
func expandChunks(stsc *mp4.Stsc, sampleCount, track int) ([]int, error) {
	if len(stsc.Entries) == 0 {
		return nil, loc(fault.CodeBadContainer, "", track, -1, "empty stsc")
	}
	// First derive chunk count from first-chunk run lengths: the last
	// run extends to the final chunk, whose index we discover from the
	// total sample count after expansion. Iterate entries directly.
	var chunks []int
	entry := stsc.Entries
	for i, e := range entry {
		if e.FirstChunk == 0 || e.SamplesPerChunk == 0 {
			return nil, loc(fault.CodeBadContainer, "", track, -1,
				"invalid stsc entry %d", i)
		}
		start := int(e.FirstChunk - 1) // to 0-based
		var end int
		if i+1 < len(entry) {
			end = int(entry[i+1].FirstChunk - 1)
		} else {
			// Tentatively extend; trimmed after sample accounting.
			end = start + (sampleCount / int(e.SamplesPerChunk)) + 1
		}
		for len(chunks) < start {
			return nil, loc(fault.CodeBadContainer, "", track, -1,
				"stsc first-chunk gap at chunk %d", len(chunks)+1)
		}
		for c := start; c < end; c++ {
			chunks = append(chunks, int(e.SamplesPerChunk))
		}
	}
	// Trim so the sum of samples per chunk equals sampleCount.
	total := 0
	for i, pc := range chunks {
		total += pc
		if total == sampleCount {
			return chunks[:i+1], nil
		}
		if total > sampleCount {
			return nil, loc(fault.CodeBadContainer, "", track, -1,
				"stsc accounts for %d samples, stsz has %d", total, sampleCount)
		}
	}
	return nil, loc(fault.CodeBadContainer, "", track, -1,
		"stsc accounts for %d of %d samples", total, sampleCount)
}

func readOffsets(stco *mp4.Stco, co64 *mp4.Co64, chunkCount, track int) ([]int64, error) {
	if stco != nil && co64 != nil {
		return nil, loc(fault.CodeBadContainer, "", track, -1,
			"both stco and co64 present")
	}
	if stco != nil {
		if len(stco.ChunkOffset) != chunkCount {
			return nil, loc(fault.CodeBadContainer, "", track, -1,
				"stco has %d offsets for %d chunks", len(stco.ChunkOffset), chunkCount)
		}
		out := make([]int64, chunkCount)
		for i, o := range stco.ChunkOffset {
			out[i] = int64(o)
		}
		return out, nil
	}
	if len(co64.ChunkOffset) != chunkCount {
		return nil, loc(fault.CodeBadContainer, "", track, -1,
			"co64 has %d offsets for %d chunks", len(co64.ChunkOffset), chunkCount)
	}
	out := make([]int64, chunkCount)
	for i, o := range co64.ChunkOffset {
		if o > uint64(1<<63)-1 {
			return nil, loc(fault.CodeBadContainer, "", track, -1,
				"co64 offset %d overflows int64", o)
		}
		out[i] = int64(o)
	}
	return out, nil
}

// VerifyPayloadBounds checks every sample extent stays inside the mdat
// region and inside the file. Called after all tracks are read so the
// caller can pass the known mdat extent and logical file size.
func (f *File) VerifyPayloadBounds() error {
	for _, t := range f.Tracks {
		for _, s := range t.Samples {
			end := s.DataOffset + s.Size
			if s.DataOffset < 0 || end > f.Size {
				return loc(fault.CodeTruncated, f.Path, t.Index, s.DataOffset,
					"sample %d extent [%d,%d) exceeds file size %d",
					s.Index, s.DataOffset, end, f.Size)
			}
			if f.MdatOffset >= 0 && (s.DataOffset < f.MdatOffset ||
				end > f.MdatOffset+f.MdatSize) {
				return loc(fault.CodeTruncated, f.Path, t.Index, s.DataOffset,
					"sample %d extent outside mdat box", s.Index)
			}
		}
	}
	return nil
}

func loc(code, path string, track int, offset int64, format string, args ...any) *fault.Error {
	e := fault.New(code, format, args...)
	e.Track = track
	e.Offset = offset
	e.Path = path
	return e
}
