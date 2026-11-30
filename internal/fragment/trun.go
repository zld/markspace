package fragment

import (
	"avcheck/internal/fault"
	"avcheck/internal/video"
)

// parseTrun decodes one trun and appends its samples to the track fragment.
// Sample data offsets are validated against the mdat payload immediately so
// an out-of-range run is reported with the trun byte offset.
func (tf *TrackFragment) parseTrun(data []byte, h boxHeader, frag *Fragment) error {
	version, err := readU8(data, h.payload, h.end)
	if err != nil {
		return err
	}
	// go-mp4 decodes the run header and confirms the sample count matches
	// the entries it could read; the parser still tracks entry byte offsets
	// itself so faults can name the exact field.
	boxCount, boxDataOffset, entryCount, err := decodeTrun(data, h)
	if err != nil {
		return err
	}
	count, err := readU32(data, h.payload+4, h.end)
	if err != nil {
		return err
	}
	if boxCount != count || entryCount != int(count) {
		return fault.New(fault.StageParse, fault.ReasonTruncatedBox, h.offset,
			"trun sample_count %d disagrees with the %d entries read", count, entryCount)
	}
	flags := uint32(data[h.payload+1])<<16 | uint32(data[h.payload+2])<<8 | uint32(data[h.payload+3])
	pos := h.payload + 8
	dataOffset := int64(boxDataOffset)
	haveDataOffset := flags&0x000001 != 0
	if haveDataOffset {
		pos += 4
	}
	var firstFlags uint32
	haveFirstFlags := false
	if flags&0x000004 != 0 {
		v, err := readU32(data, pos, h.end)
		if err != nil {
			return err
		}
		firstFlags = v
		haveFirstFlags = true
		pos += 4
	}
	hasDuration := flags&0x000100 != 0
	hasSize := flags&0x000200 != 0
	hasFlags := flags&0x000400 != 0
	hasCTO := flags&0x000800 != 0
	perEntry := int64(0)
	for _, present := range []bool{hasDuration, hasSize, hasFlags, hasCTO} {
		if present {
			perEntry += 4
		}
	}
	if pos+perEntry*int64(count) > h.end {
		return fault.New(fault.StageParse, fault.ReasonTruncatedBox, h.offset,
			"trun declares %d samples needing %d bytes but only %d remain",
			count, perEntry*int64(count), h.end-pos)
	}

	// The first sample's address. trun data_offset is relative to the base
	// data offset (the moof start by default); without it the run starts at
	// the first byte after the moof.
	var runStart int64
	switch {
	case haveDataOffset:
		runStart = tf.BaseDataOffset + dataOffset
	case tf.BaseDataOffset != frag.MoofOffset:
		runStart = tf.BaseDataOffset
	default:
		runStart = frag.MoofOffset + frag.MoofSize
	}
	cursor := runStart
	mdatStart := frag.MdatPayloadOffset
	mdatEnd := frag.MdatPayloadOffset + frag.MdatSize

	for i := uint32(0); i < count; i++ {
		var dur, size, sflags uint32
		var cto int64
		if hasDuration {
			dur = beU32(data[pos : pos+4])
			pos += 4
		} else {
			dur = tf.defaultDuration
		}
		if hasSize {
			size = beU32(data[pos : pos+4])
			pos += 4
		} else {
			size = tf.defaultSize
		}
		if hasFlags {
			sflags = beU32(data[pos : pos+4])
			pos += 4
		} else {
			sflags = tf.defaultFlags
		}
		if hasCTO {
			raw := beU32(data[pos : pos+4])
			pos += 4
			if version == 0 {
				cto = int64(raw)
			} else {
				cto = int64(int32(raw))
			}
		}
		if i == 0 && haveFirstFlags {
			sflags = firstFlags
		}
		if size == 0 {
			return fault.New(fault.StageParse, fault.ReasonSampleOutOfRange, h.offset,
				"sample %d has zero size and cannot be located", i)
		}
		if cursor < mdatStart || cursor+int64(size) > mdatEnd {
			return fault.New(fault.StageParse, fault.ReasonSampleOutOfRange, h.offset,
				"sample %d byte range [%d,%d) is outside mdat payload [%d,%d)",
				i, cursor, cursor+int64(size), mdatStart, mdatEnd)
		}
		s := Sample{
			TrackID:           tf.TrackID,
			DurationTicks:     dur,
			Size:              size,
			Flags:             sflags,
			CompositionOffset: cto,
			DataOffset:        cursor,
			Sync:              sflags&sampleFlagNonSync == 0,
		}
		cursor += int64(size)
		tf.Samples = append(tf.Samples, s)
	}
	return nil
}

// sampleFlagNonSync is the sample_is_non_sync_sample bit in the sample flags.
const sampleFlagNonSync = 0x00010000

// parseTrafColr records a color description carried inside a traf.
func (tf *TrackFragment) parseTrafColr(data []byte, h boxHeader) error {
	c, err := video.ParseColr(data[h.payload:h.end], h.offset)
	if err != nil {
		return err
	}
	tf.Colors = append(tf.Colors, c)
	return nil
}
