package media

import (
	"encoding/binary"
	"io"
	"os"

	mp4 "github.com/abema/go-mp4"

	"mediasync/model"
)

// ParseMP4 reads a segment file through go-mp4, expands per-sample timing
// from stts (so variable frame rates are honored) and verifies that the mdat
// box reaches its declared end. Truncation is reported with the byte offset,
// never silently repaired.
func ParseMP4(path string) (*Segment, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, model.NewError(model.CatMissingSegment, path, err.Error())
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, model.NewError(model.CatMalformedMedia, path, err.Error())
	}
	fileSize := info.Size()

	// Structural sanity: every top-level box header must be fully readable and
	// no declared box may extend past EOF. This catches truncated files even
	// before sample extraction.
	if err := checkBoxBoundaries(f, fileSize, path); err != nil {
		return nil, err
	}

	stblPath := mp4.BoxPath{mp4.BoxTypeMoov(), mp4.BoxTypeTrak(), mp4.BoxTypeMdia(),
		mp4.BoxTypeMinf(), mp4.BoxTypeStbl()}
	mdhdPath := mp4.BoxPath{mp4.BoxTypeMoov(), mp4.BoxTypeTrak(), mp4.BoxTypeMdia(),
		mp4.BoxTypeMdhd()}

	mdhdBoxes, err := mp4.ExtractBoxWithPayload(f, nil, mdhdPath)
	if err != nil || len(mdhdBoxes) != 1 {
		return nil, model.NewError(model.CatMalformedMedia, path, "mdhd box not found")
	}
	mdhd := mdhdBoxes[0].Payload.(*mp4.Mdhd)
	if mdhd.Timescale == 0 {
		return nil, model.NewError(model.CatInvalidDuration, path, "zero media timescale")
	}

	sttsBoxes, err := mp4.ExtractBoxWithPayload(f, nil, append(stblPath, mp4.BoxTypeStts()))
	if err != nil || len(sttsBoxes) != 1 {
		return nil, model.NewError(model.CatMalformedMedia, path, "stts box not found")
	}
	stszBoxes, err := mp4.ExtractBoxWithPayload(f, nil, append(stblPath, mp4.BoxTypeStsz()))
	if err != nil || len(stszBoxes) != 1 {
		return nil, model.NewError(model.CatMalformedMedia, path, "stsz box not found")
	}
	stcoBoxes, err := mp4.ExtractBoxWithPayload(f, nil, append(stblPath, mp4.BoxTypeStco()))
	if err != nil || len(stcoBoxes) != 1 {
		return nil, model.NewError(model.CatMalformedMedia, path, "stco box not found")
	}
	mdatBoxes, err := mp4.ExtractBox(f, nil, mp4.BoxPath{mp4.BoxTypeMdat()})
	if err != nil || len(mdatBoxes) != 1 {
		return nil, model.NewError(model.CatMalformedMedia, path, "mdat box not found")
	}

	stts := sttsBoxes[0].Payload.(*mp4.Stts)
	stsz := stszBoxes[0].Payload.(*mp4.Stsz)
	stco := stcoBoxes[0].Payload.(*mp4.Stco)
	mdatInfo := mdatBoxes[0]
	mdatEnd := int64(mdatInfo.Offset + mdatInfo.Size)

	// Expand per-sample deltas from stts run-length entries (VFR-safe).
	deltas, derr := expandStts(stts, path)
	if derr != nil {
		return nil, derr
	}
	sizes, serr := expandStsz(stsz, path)
	if serr != nil {
		return nil, serr
	}
	if len(deltas) != len(sizes) {
		return nil, model.NewError(model.CatInvalidDuration, path,
			"stts/stsz sample counts disagree")
	}
	if len(stco.ChunkOffset) != 1 {
		return nil, model.NewError(model.CatMalformedMedia, path,
			"single-chunk segments expected")
	}

	seg := &Segment{
		Source:    path,
		Timescale: mdhd.Timescale,
		MdatEnd:   mdatEnd,
		FileSize:  fileSize,
	}
	var cursor int64
	var timeTicks uint64
	for i := range deltas {
		off := int64(stco.ChunkOffset[0]) + cursor
		if off+int64(sizes[i]) > fileSize {
			return nil, model.NewError(model.CatTruncatedMedia, path,
				"sample payload extends past end of file").
				AtOffset(off).AtSample(int64(i))
		}
		payload := make([]byte, sizes[i])
		if _, err := f.ReadAt(payload, off); err != nil {
			return nil, model.NewError(model.CatTruncatedMedia, path,
				"cannot read sample payload: "+err.Error()).
				AtOffset(off).AtSample(int64(i))
		}
		seg.Samples = append(seg.Samples, Sample{
			Index:     i,
			Offset:    off,
			Size:      sizes[i],
			StartNS:   ticksToNS(timeTicks, mdhd.Timescale),
			DeltaNS:   ticksToNS(uint64(deltas[i]), mdhd.Timescale),
			StartTick: timeTicks,
			DeltaTick: deltas[i],
			Payload:   payload,
		})
		cursor += int64(sizes[i])
		timeTicks += uint64(deltas[i])
	}

	// The mdat box must consume exactly through its declared size; otherwise
	// the segment was cut mid-box.
	if mdatEnd > fileSize {
		return nil, model.NewError(model.CatTruncatedMedia, path,
			"mdat box truncated: declared end past EOF").
			AtOffset(fileSize)
	}
	seg.FileSize = fileSize
	return seg, nil
}

func checkBoxBoundaries(r io.ReadSeeker, fileSize int64, path string) error {
	var off int64
	for off < fileSize {
		header := make([]byte, 8)
		n, err := readAt(r, header, off)
		if err != nil || n != 8 {
			return model.NewError(model.CatTruncatedMedia, path,
				"truncated box header").AtOffset(off)
		}
		size := int64(binary.BigEndian.Uint32(header[:4]))
		if size == 1 { // 64-bit largesize follows
			ext := make([]byte, 8)
			if _, err := readAt(r, ext, off+8); err != nil {
				return model.NewError(model.CatTruncatedMedia, path,
					"truncated 64-bit box size").AtOffset(off)
			}
		}
		if size < 8 {
			return model.NewError(model.CatMalformedMedia, path,
				"illegal box size").AtOffset(off)
		}
		if off+size > fileSize {
			return model.NewError(model.CatTruncatedMedia, path,
				"box extends past end of file").AtOffset(off)
		}
		off += size
	}
	return nil
}

// readAt performs a positioned read on a ReadSeeker without requiring the
// ReaderAt interface.
func readAt(r io.ReadSeeker, p []byte, off int64) (int, error) {
	if _, err := r.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	return io.ReadFull(r, p)
}

func expandStts(stts *mp4.Stts, path string) ([]uint32, error) {
	var out []uint32
	for _, e := range stts.Entries {
		if e.SampleDelta == 0 {
			return nil, model.NewError(model.CatInvalidDuration, path,
				"zero stts sample delta")
		}
		for k := uint32(0); k < e.SampleCount; k++ {
			out = append(out, e.SampleDelta)
		}
	}
	if len(out) == 0 {
		return nil, model.NewError(model.CatMalformedMedia, path, "empty stts")
	}
	return out, nil
}

func expandStsz(stsz *mp4.Stsz, path string) ([]uint32, error) {
	if stsz.SampleSize != 0 {
		out := make([]uint32, stsz.SampleCount)
		for i := range out {
			out[i] = stsz.SampleSize
		}
		return out, nil
	}
	if int(stsz.SampleCount) != len(stsz.EntrySize) {
		return nil, model.NewError(model.CatMalformedMedia, path,
			"stsz entry count mismatch")
	}
	return append([]uint32(nil), stsz.EntrySize...), nil
}

func ticksToNS(ticks uint64, rate uint32) int64 {
	if rate == 0 {
		return 0
	}
	// Round to nearest rather than truncate: VFR deltas are small integer
	// tick counts and truncation would open gaps between adjacent samples.
	return int64((ticks*1_000_000_000 + uint64(rate)/2) / uint64(rate))
}
