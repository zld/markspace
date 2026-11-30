package fragment

import (
	"avcheck/internal/audio"
	"avcheck/internal/clock"
	"avcheck/internal/fault"
	"avcheck/internal/video"
)

// parseTrak decodes one trak: track id, mdhd timescale, handler type and the
// first sample entry (audio layout/rate or video color).
func parseTrak(data []byte, trak boxHeader) (*TrackInfo, error) {
	tr := &TrackInfo{Valid: true}
	err := walkBoxes(data, trak.payload, trak.end, []string{"moov", "trak"}, func(h boxHeader, path []string) error {
		if isContainer(h.typ) {
			return walkTrak(data, h, path, tr)
		}
		switch h.typ {
		case "tkhd":
			version, err := readU8(data, h.payload, h.end)
			if err != nil {
				return err
			}
			idOff := h.payload + 12
			if version == 1 {
				idOff = h.payload + 20
			}
			id, err := readU32(data, idOff, h.end)
			if err != nil {
				return err
			}
			tr.TrackID = id
			return nil
		case "mdia":
			tr.TimescaleOffset = h.payload
		case "mdhd":
			return parseMdhd(data, h, tr)
		case "hdlr":
			if h.payload+12 <= h.end {
				tr.Handler = boxTypeString(data[h.payload+8 : h.payload+12])
			}
			return nil
		case "stsd":
			return parseStsd(data, h, tr)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if tr.TrackID == 0 {
		return nil, fault.New(fault.StageParse, fault.ReasonMissingBox, trak.offset, "trak has no tkhd track id")
	}
	if tr.Timescale == 0 {
		return nil, fault.New(fault.StageParse, fault.ReasonInvalidTimescale, tr.TimescaleOffset,
			"track %d declares timescale 0", tr.TrackID)
	}
	tl, err := clock.New(tr.Timescale, tr.TimescaleOffset)
	if err != nil {
		return nil, err
	}
	tr.Timeline = tl
	return tr, nil
}

// walkTrak descends into trak containers.
func walkTrak(data []byte, h boxHeader, path []string, tr *TrackInfo) error {
	return walkBoxes(data, h.payload, h.end, append(path, h.typ), func(child boxHeader, childPath []string) error {
		if isContainer(child.typ) {
			return walkTrak(data, child, childPath, tr)
		}
		switch child.typ {
		case "mdhd":
			return parseMdhd(data, child, tr)
		case "hdlr":
			if child.payload+12 <= child.end {
				tr.Handler = boxTypeString(data[child.payload+8 : child.payload+12])
			}
			return nil
		case "stsd":
			return parseStsd(data, child, tr)
		}
		return nil
	})
}

func parseMdhd(data []byte, h boxHeader, tr *TrackInfo) error {
	version, err := readU8(data, h.payload, h.end)
	if err != nil {
		return err
	}
	tsOff := h.payload + 12
	if version == 1 {
		tsOff = h.payload + 20
	}
	ts, err := readU32(data, tsOff, h.end)
	if err != nil {
		return err
	}
	if ts == 0 {
		return fault.New(fault.StageParse, fault.ReasonInvalidTimescale, tsOff,
			"mdhd timescale is zero")
	}
	tr.Timescale = ts
	tr.TimescaleOffset = tsOff
	return nil
}

// parseStsd walks the first sample entry of an stsd box.
func parseStsd(data []byte, h boxHeader, tr *TrackInfo) error {
	entriesOff := h.payload + 8 // version/flags + entry_count
	if entriesOff > h.end {
		return fault.New(fault.StageParse, fault.ReasonTruncatedBox, h.offset, "stsd header is truncated")
	}
	return walkBoxes(data, entriesOff, h.end, []string{"moov", "trak", "mdia", "minf", "stbl", "stsd"},
		func(entry boxHeader, path []string) error {
			if tr.SampleEntryType != "" {
				return nil
			}
			tr.SampleEntryType = entry.typ
			tr.SampleEntryOffset = entry.offset
			switch entry.typ {
			case "mp4a", "enca":
				return parseAudioEntry(data, entry, tr)
			case "avc1", "hvc1", "hev1", "av01":
				return parseVisualEntry(data, entry, tr)
			}
			return nil
		})
}

func parseAudioEntry(data []byte, entry boxHeader, tr *TrackInfo) error {
	// SampleEntry(8) + version(2)+rev(2)+vendor(4)+channels(2)+bits(2)
	base := entry.payload + 8
	chOff := base + 8
	ch, err := readU16(data, chOff, entry.end)
	if err != nil {
		return err
	}
	rateFixed, err := readU32(data, chOff+8, entry.end)
	if err != nil {
		return err
	}
	tr.ChannelCount = ch
	tr.SampleRateHz = rateFixed >> 16
	if tr.SampleRateHz == 0 {
		return fault.New(fault.StageParse, fault.ReasonSampleRate, chOff+8,
			"audio sample entry declares sample rate 0")
	}
	return walkBoxes(data, chOff+12, entry.end, []string{"moov", "trak", "stsd", "mp4a"},
		func(h boxHeader, path []string) error {
			if h.typ != "chnl" {
				return nil
			}
			c, err := audio.ParseChnl(data[h.payload:h.end], h.payload)
			if err != nil {
				return err
			}
			tr.Chnl = &c
			tr.ChnlOffset = h.payload
			return nil
		})
}

func parseVisualEntry(data []byte, entry boxHeader, tr *TrackInfo) error {
	// VisualSampleEntry fixed part ends after 78 bytes of sample entry.
	start := entry.payload + 78
	if start > entry.end {
		return fault.New(fault.StageParse, fault.ReasonTruncatedBox, entry.offset,
			"visual sample entry is truncated")
	}
	return walkBoxes(data, start, entry.end, []string{"moov", "trak", "stsd", "avc1"},
		func(h boxHeader, path []string) error {
			if h.typ != "colr" {
				return nil
			}
			c, err := video.ParseColr(data[h.payload:h.end], h.offset)
			if err != nil {
				return err
			}
			tr.Colors = append(tr.Colors, c)
			return nil
		})
}

// parseFragment decodes one moof and its following mdat.
func parseFragment(data []byte, moof Box, mdat *Box, index int) (*Fragment, error) {
	if mdat == nil {
		return nil, fault.New(fault.StageParse, fault.ReasonMissingMdat, moof.Offset,
			"moof at byte %d has no following mdat", moof.Offset)
	}
	frag := &Fragment{
		Index:             index,
		MoofOffset:        moof.Offset,
		MoofSize:          moof.Size,
		MdatOffset:        mdat.Offset,
		MdatPayloadOffset: mdat.Offset + mdat.HeaderSize,
		MdatSize:          mdat.Size - mdat.HeaderSize,
	}
	moofEnd := moof.Offset + moof.Size
	err := walkBoxes(data, moof.Offset+moof.HeaderSize, moofEnd, []string{"moof"}, func(h boxHeader, path []string) error {
		frag.Boxes = append(frag.Boxes, Box{Type: h.typ, Path: "moof/" + h.typ, Offset: h.offset, Size: h.size, HeaderSize: h.headerSize})
		switch h.typ {
		case "mfhd":
			seq, err := readU32(data, h.payload+4, h.end)
			if err != nil {
				return err
			}
			frag.SequenceNumber = seq
			frag.SequenceOffset = h.offset
			return nil
		case "traf":
			return parseTraf(data, h, frag, mdat)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(frag.Tracks) == 0 {
		return nil, fault.New(fault.StageParse, fault.ReasonMissingBox, moof.Offset,
			"moof at byte %d has no traf", moof.Offset)
	}
	return frag, nil
}

func parseTraf(data []byte, traf boxHeader, frag *Fragment, mdat *Box) error {
	tf := &TrackFragment{TfhdOffset: -1, TfdtOffset: -1}
	var tfhd boxHeader
	var haveTfhd bool
	err := walkBoxes(data, traf.payload, traf.end, []string{"moof", "traf"}, func(h boxHeader, path []string) error {
		frag.Boxes = append(frag.Boxes, Box{Type: h.typ, Path: "moof/traf/" + h.typ, Offset: h.offset, Size: h.size, HeaderSize: h.headerSize})
		switch h.typ {
		case "tfhd":
			tfhd = h
			haveTfhd = true
			id, err := readU32(data, h.payload+4, h.end)
			if err != nil {
				return err
			}
			tf.TrackID = id
			tf.TfhdOffset = h.offset
			flags := uint32(data[h.payload+1])<<16 | uint32(data[h.payload+2])<<8 | uint32(data[h.payload+3])
			tf.setTfhdDefaults(data, h, flags)
			if err := tf.parseBaseDataOffset(data, h, flags, frag); err != nil {
				return err
			}
			return nil
		case "tfdt":
			tf.TfdtOffset = h.offset
			return tf.parseTfdt(data, h)
		case "trun":
			tf.TrunOffsets = append(tf.TrunOffsets, h.offset)
			return tf.parseTrun(data, h, frag)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !haveTfhd {
		return fault.New(fault.StageParse, fault.ReasonMissingBox, traf.offset, "traf has no tfhd")
	}
	if tf.TrackID == 0 {
		return fault.New(fault.StageParse, fault.ReasonMissingBox, tfhd.offset, "tfhd has track id 0")
	}
	frag.Tracks = append(frag.Tracks, tf)
	return nil
}

// tfhd is written once per traf; the helpers below keep parser state local.
func (tf *TrackFragment) setTfhdDefaults(data []byte, h boxHeader, flags uint32) {
	tf.defaultDuration, tf.defaultSize, tf.defaultFlags = 0, 0, 0
	pos := h.payload + 8
	if flags&0x000001 != 0 {
		pos += 8
	}
	if flags&0x000002 != 0 {
		pos += 4
	}
	if flags&0x000008 != 0 {
		tf.defaultDuration = beU32(data[pos : pos+4])
		pos += 4
	}
	if flags&0x000010 != 0 {
		tf.defaultSize = beU32(data[pos : pos+4])
	}
	if flags&0x000020 != 0 {
		pos += 4
		tf.defaultFlags = beU32(data[pos : pos+4])
	}
}

func (tf *TrackFragment) parseBaseDataOffset(data []byte, h boxHeader, flags uint32, frag *Fragment) error {
	if flags&0x000001 != 0 {
		v, err := readU64(data, h.payload+8, h.end)
		if err != nil {
			return err
		}
		tf.BaseDataOffset = int64(v)
		return nil
	}
	// Base data offset defaults to the start of the enclosing moof.
	tf.BaseDataOffset = frag.MoofOffset
	return nil
}

func (tf *TrackFragment) parseTfdt(data []byte, h boxHeader) error {
	version, err := readU8(data, h.payload, h.end)
	if err != nil {
		return err
	}
	if version == 1 {
		v, err := readU64(data, h.payload+4, h.end)
		if err != nil {
			return err
		}
		tf.BaseDecodeTime = v
	} else {
		v, err := readU32(data, h.payload+4, h.end)
		if err != nil {
			return err
		}
		tf.BaseDecodeTime = uint64(v)
	}
	return nil
}
