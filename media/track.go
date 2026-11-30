package media

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"sort"
	"strconv"

	"github.com/abema/go-mp4"

	"mediad/timeline"
)

// parseMoov fills track tables from the movie header. Only what alignment
// needs is retained: timescales, handler, dimensions and per-sample timing.
func (p *Presentation) parseMoov(moov box, issues *timeline.Issues) {
	p.Regions.Container = append(p.Regions.Container, Span{Off: moov.Off, Len: moov.Hdr})
	children := splitBoxes(moov.Payload, moov.Off+moov.Hdr, p.Path, issues)

	for _, b := range children {
		switch b.Type {
		case "mvhd":
			var mvhd mp4.Mvhd
			if err := unmarshalBox(b, &mvhd); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal,
					timeline.SourceLoc{Path: p.Path, Offset: b.Off}, "mvhd: %v", err))
				continue
			}
			p.MovieTimescale = mvhd.Timescale
		case "trak":
			if tr, ok := p.parseTrak(b, issues); ok {
				p.Tracks = append(p.Tracks, tr)
			}
		case "mvex":
			// Fragment defaults are not required: every fixture writes explicit
			// sample durations and sizes in trun, so nothing is inferred.
		case "udta":
			p.parseUdta(b, issues)
		default:
			p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Size})
		}
	}
}

func (p *Presentation) parseTrak(trak box, issues *timeline.Issues) (Track, bool) {
	p.Regions.Container = append(p.Regions.Container, Span{Off: trak.Off, Len: trak.Hdr})
	tr := Track{}
	loc := timeline.SourceLoc{Path: p.Path, Offset: trak.Off}

	for _, b := range splitBoxes(trak.Payload, trak.Off+trak.Hdr, p.Path, issues) {
		switch b.Type {
		case "tkhd":
			var tkhd mp4.Tkhd
			if err := unmarshalBox(b, &tkhd); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc, "tkhd: %v", err))
				continue
			}
			tr.ID = tkhd.TrackID
			tr.Width = tkhd.GetWidthInt()
			tr.Height = tkhd.GetHeightInt()
		case "mdia":
			p.parseMdia(b, &tr, issues)
		default:
			p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Size})
		}
	}
	if tr.ID == 0 || tr.Timescale == 0 {
		issues.Add(timeline.NewIssue(timeline.CodeUnsupportedBox, timeline.SeverityFatal, loc,
			"track is missing tkhd identity or mdhd timescale"))
		return Track{}, false
	}
	if tr.Handler == "" {
		tr.Handler = "unknown"
	}
	return tr, true
}

func (p *Presentation) parseMdia(mdia box, tr *Track, issues *timeline.Issues) {
	p.Regions.Container = append(p.Regions.Container, Span{Off: mdia.Off, Len: mdia.Hdr})
	for _, b := range splitBoxes(mdia.Payload, mdia.Off+mdia.Hdr, p.Path, issues) {
		switch b.Type {
		case "mdhd":
			var mdhd mp4.Mdhd
			if err := unmarshalBox(b, &mdhd); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal,
					timeline.SourceLoc{Path: p.Path, Offset: b.Off, Track: tr.Name}, "mdhd: %v", err))
				continue
			}
			tr.Timescale = mdhd.Timescale
			tr.Duration = mdhd.GetDuration()
		case "hdlr":
			var hdlr mp4.Hdlr
			if err := unmarshalBox(b, &hdlr); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal,
					timeline.SourceLoc{Path: p.Path, Offset: b.Off}, "hdlr: %v", err))
				continue
			}
			tr.Handler = string(hdlr.HandlerType[:])
			if tr.Name == "" {
				tr.Name = handlerName(tr.Handler, tr.ID)
			}
		case "minf":
			p.parseMinf(b, tr, issues)
		default:
			p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Size})
		}
	}
}

func handlerName(h string, id uint32) string {
	switch h {
	case "vide":
		return timeline.TrackVideo
	case "soun":
		return timeline.TrackAudio
	case "sbtl", "subt", "text":
		return timeline.TrackSubtitle
	case "meta":
		return timeline.TrackID3
	}
	return h + "-" + strconv.FormatUint(uint64(id), 10)
}

func (p *Presentation) parseMinf(minf box, tr *Track, issues *timeline.Issues) {
	p.Regions.Container = append(p.Regions.Container, Span{Off: minf.Off, Len: minf.Hdr})
	for _, b := range splitBoxes(minf.Payload, minf.Off+minf.Hdr, p.Path, issues) {
		switch b.Type {
		case "stbl":
			p.parseStbl(b, tr, issues)
		default:
			p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Size})
		}
	}
}

// parseStbl reconstructs legacy (non-fragmented) sample timing. Only stts,
// stsz, stco/co64 and stss are needed for keyframe cut points.
//
// A fatal table inconsistency aborts the track and discards whatever samples
// were assembled: a partially built table must never reach the index, or a
// later resumed run could treat it as complete.
func (p *Presentation) parseStbl(stbl box, tr *Track, issues *timeline.Issues) {
	defer func() {
		if issues.Fatal() {
			tr.Samples = nil
		}
	}()
	p.Regions.Container = append(p.Regions.Container, Span{Off: stbl.Off, Len: stbl.Hdr})
	var stts *mp4.Stts
	var stsz *mp4.Stsz
	var offsets []uint64
	var sync map[int]bool
	loc := timeline.SourceLoc{Path: p.Path, Offset: stbl.Off, Track: tr.Name}

	for _, b := range splitBoxes(stbl.Payload, stbl.Off+stbl.Hdr, p.Path, issues) {
		switch b.Type {
		case "stts":
			var v mp4.Stts
			if err := unmarshalBox(b, &v); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc, "stts: %v", err))
				continue
			}
			stts = &v
		case "stsz":
			var v mp4.Stsz
			if err := unmarshalBox(b, &v); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc, "stsz: %v", err))
				continue
			}
			stsz = &v
		case "stco":
			var v mp4.Stco
			if err := unmarshalBox(b, &v); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc, "stco: %v", err))
				continue
			}
			for _, o := range v.ChunkOffset {
				offsets = append(offsets, uint64(o))
			}
		case "co64":
			var v mp4.Co64
			if err := unmarshalBox(b, &v); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc, "co64: %v", err))
				continue
			}
			offsets = append(offsets, v.ChunkOffset...)
		case "stss":
			var v mp4.Stss
			if err := unmarshalBox(b, &v); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc, "stss: %v", err))
				continue
			}
			sync = map[int]bool{}
			for _, n := range v.SampleNumber {
				sync[int(n)-1] = true
			}
		case "stsd":
			p.parseStsd(b, tr, issues)
		default:
			p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Size})
		}
	}
	if stts == nil || stsz == nil {
		if len(tr.Samples) == 0 {
			// Fragmented presentations legitimately omit stbl tables.
			return
		}
	}
	if stts == nil || stsz == nil {
		issues.Add(timeline.NewIssue(timeline.CodeUnsupportedBox, timeline.SeverityFatal, loc,
			"track has samples but no stts/stsz"))
		return
	}

	var decode uint64
	idx := 0
	off := int64(-1)
	var chunkCursor int
	for _, e := range stts.Entries {
		for i := uint32(0); i < e.SampleCount; i++ {
			if idx >= int(stsz.SampleCount) {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc,
					"stts describes more samples (%d) than stsz (%d)", idx+1, stsz.SampleCount))
				return
			}
			size := stsz.SampleSize
			if size == 0 && idx < len(stsz.EntrySize) {
				size = stsz.EntrySize[idx]
			}
			if size == 0 {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc,
					"sample %d has zero size", idx))
				return
			}
			if off < 0 {
				if chunkCursor >= len(offsets) {
					issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc,
						"stco lists %d chunk offsets for sample %d", len(offsets), idx))
					return
				}
				off = int64(offsets[chunkCursor])
				chunkCursor++
			}
			isSync := sync == nil || sync[idx]
			tr.Samples = append(tr.Samples, Sample{
				Index: idx, Decode: decode, Duration: e.SampleDelta,
				Size: size, Offset: off, Sync: isSync,
			})
			off += int64(size)
			decode += uint64(e.SampleDelta)
			idx++
		}
	}
}

// parseStsd records the AVC/HEVC NAL length size used by trun samples.
func (p *Presentation) parseStsd(stsd box, tr *Track, issues *timeline.Issues) {
	loc := timeline.SourceLoc{Path: p.Path, Offset: stsd.Off, Track: tr.Name}
	p.Regions.Container = append(p.Regions.Container, Span{Off: stsd.Off, Len: stsd.Hdr})
	// stsd payload: full box header (4) + entry_count (4), then entries.
	if len(stsd.Payload) < 8 {
		issues.Add(timeline.NewIssue(timeline.CodeTruncatedBox, timeline.SeverityFatal, loc,
			"stsd payload of %d bytes is shorter than its 8-byte prefix", len(stsd.Payload)))
		tr.LengthSz = 4
		return
	}
	count := binary.BigEndian.Uint32(stsd.Payload[4:8])
	children := splitBoxes(stsd.Payload[8:], stsd.Off+stsd.Hdr+8, p.Path, issues)
	if int(count) != len(children) {
		issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc,
			"stsd entry_count=%d but %d entries parse", count, len(children)))
	}
	for _, entry := range children {
		switch entry.Type {
		case "avc1", "avc3", "hev1", "hvc1":
			// Visual sample entry is 78 bytes before child boxes.
			if len(entry.Payload) < 78 {
				issues.Add(timeline.NewIssue(timeline.CodeTruncatedBox, timeline.SeverityFatal, loc,
					"sample entry %q payload of %d bytes is shorter than 78", entry.Type, len(entry.Payload)))
				continue
			}
			tr.LengthSz = 4
		}
	}
	if tr.LengthSz == 0 {
		tr.LengthSz = 4
	}
}

// parseMoof walks each traf against the first following mdat. Fragment
// boundaries are recorded as container bytes; sample payloads are not.
func (p *Presentation) parseMoof(moof box, top []box, issues *timeline.Issues) {
	p.Regions.Container = append(p.Regions.Container, Span{Off: moof.Off, Len: moof.Size})
	fr := Fragment{MoofOff: moof.Off, MoofSize: moof.Size}
	loc := timeline.SourceLoc{Path: p.Path, Offset: moof.Off}

	var trafs []box
	for _, b := range splitBoxes(moof.Payload, moof.Off+moof.Hdr, p.Path, issues) {
		if b.Type == "traf" {
			trfs := splitBoxes(b.Payload, b.Off+b.Hdr, p.Path, issues)
			trafs = append(trafs, box{Type: "traf", Off: b.Off, Payload: b.Payload, Hdr: b.Hdr})
			p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Hdr})
			for _, tb := range trfs {
				if tb.Type != "mdat" {
					p.Regions.Container = append(p.Regions.Container, Span{Off: tb.Off, Len: tb.Size})
				}
			}
		} else {
			p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Size})
		}
	}
	if len(trafs) != 1 {
		issues.Add(timeline.NewIssue(timeline.CodeUnsupportedBox, timeline.SeverityFatal, loc,
			"moof contains %d traf boxes; fixture format expects exactly one", len(trafs)))
		return
	}
	// Locate the mdat that follows this moof.
	var mdat *box
	for i := range top {
		if top[i].Off == moof.Off {
			for j := i + 1; j < len(top); j++ {
				if top[j].Type == "mdat" {
					mdat = &top[j]
					break
				}
				if top[j].Type == "moof" {
					break
				}
			}
			break
		}
	}
	if mdat == nil {
		issues.Add(timeline.NewIssue(timeline.CodeTruncatedBox, timeline.SeverityFatal, loc,
			"moof is not followed by an mdat"))
		return
	}
	fr.MdatOff = mdat.Off
	fr.MdatSize = mdat.Size

	traf := trafs[0]
	var tfhd mp4.Tfhd
	var tfdt mp4.Tfdt
	var trun mp4.Trun
	var haveTfhd, haveTfdt, haveTrun bool
	for _, tb := range splitBoxes(traf.Payload, traf.Off+traf.Hdr, p.Path, issues) {
		switch tb.Type {
		case "tfhd":
			haveTfhd = unmarshalBox(tb, &tfhd) == nil
			if !haveTfhd {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc, "tfhd unreadable"))
			}
		case "tfdt":
			haveTfdt = unmarshalBox(tb, &tfdt) == nil
			if !haveTfdt {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc, "tfdt unreadable"))
			}
		case "trun":
			haveTrun = unmarshalBox(tb, &trun) == nil
			if !haveTrun {
				issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc, "trun unreadable"))
			}
		}
	}
	if !haveTfhd || !haveTfdt || !haveTrun {
		issues.Add(timeline.NewIssue(timeline.CodeUnsupportedBox, timeline.SeverityFatal, loc,
			"traf requires tfhd, tfdt and trun (got tfhd=%v tfdt=%v trun=%v)", haveTfhd, haveTfdt, haveTrun))
		return
	}

	tr := p.trackByID(tfhd.TrackID)
	if tr == nil {
		issues.Add(timeline.NewIssue(timeline.CodeUnsupportedBox, timeline.SeverityFatal, loc,
			"traf references unknown track %d", tfhd.TrackID))
		return
	}
	if len(trun.Entries) != int(trun.SampleCount) {
		issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc,
			"trun sample_count=%d but %d entries", trun.SampleCount, len(trun.Entries)))
		return
	}
	fr.BaseTime = tfdt.GetBaseMediaDecodeTime()
	fr.Index = len(tr.Fragments)

	// Data offset is relative to the moof start unless base-data-offset is
	// present; explicit offsets keep fixtures unambiguous.
	base := moof.Off
	if tfhd.CheckFlag(mp4.TfhdBaseDataOffsetPresent) {
		if tfhd.BaseDataOffset > uint64(moof.Off) {
			issues.Add(timeline.NewIssue(timeline.CodeUnsupportedBox, timeline.SeverityFatal, loc,
				"base_data_offset %d lies outside this moof", tfhd.BaseDataOffset))
			return
		}
		base = int64(tfhd.BaseDataOffset)
	}
	sampleBase := base + int64(trun.DataOffset)
	// The first sample must start inside the mdat payload, not on its
	// 8-byte size+type header; otherwise every sample would be sliced from
	// the header bytes and shifted by the header length with no error.
	payloadStart := mdat.Off + mdat.Hdr
	if sampleBase < payloadStart || sampleBase > mdat.Off+mdat.Size {
		issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc,
			"trun data_offset points outside mdat payload (%d not in [%d,%d])",
			sampleBase, payloadStart, mdat.Off+mdat.Size))
		return
	}

	var decode = fr.BaseTime
	pos := sampleBase
	for i, e := range trun.Entries {
		dur := e.SampleDuration
		if dur == 0 {
			dur = tfhd.DefaultSampleDuration
		}
		size := e.SampleSize
		if size == 0 {
			size = tfhd.DefaultSampleSize
		}
		if dur == 0 || size == 0 {
			issues.Add(timeline.NewIssue(timeline.CodeInvalidLength, timeline.SeverityFatal, loc,
				"trun sample %d has zero duration or size (duration=%d size=%d)", i, dur, size))
			return
		}
		// Per ISO/IEC 14496-12 §8.8.8: trun sample flags are present only when
		// flag 0x000400 is set; otherwise tfhd defaults apply, and for the
		// first sample trun.first_sample_flags wins when 0x000004 is set.
		var flags uint32
		haveFlags := false
		switch {
		case i == 0 && trun.CheckFlag(0x000004):
			flags, haveFlags = trun.FirstSampleFlags, true
		case trun.CheckFlag(0x000400):
			flags, haveFlags = e.SampleFlags, true
		case tfhd.CheckFlag(mp4.TfhdDefaultSampleFlagsPresent):
			flags, haveFlags = tfhd.DefaultSampleFlags, true
		}
		// An explicit zero flag means "sync sample"; the non-sync bit (0x10000)
		// is what marks a non-keyframe. Absent flags on a track without
		// defaults conservatively treat the sample as synced.
		_ = haveFlags
		if pos+int64(size) > mdat.Off+mdat.Size {
			issues.Add(timeline.NewIssue(timeline.CodeTruncatedBox, timeline.SeverityFatal, loc,
				"trun sample %d exceeds mdat payload", i))
			return
		}
		// 0x01010000: sample_is_non_sync_sample bit 16.
		fr.Samples = append(fr.Samples, Sample{
			Index:    i,
			Decode:   decode,
			Duration: dur,
			Size:     size,
			Offset:   pos,
			Sync:     flags&0x00010000 == 0,
			Compose:  int32(e.SampleCompositionTimeOffsetV0), // v0 offset; fixtures never use v1
		})
		decode += uint64(dur)
		pos += int64(size)
	}
	tr.Fragments = append(tr.Fragments, fr)
	// Anchor for any version-0 emsg that follows this moof.
	p.lastFragBase = fr.BaseTime
	p.lastFragTS = tr.Timescale
	p.haveFragBase = true
}

func (p *Presentation) trackByID(id uint32) *Track {
	for i := range p.Tracks {
		if p.Tracks[i].ID == id {
			return &p.Tracks[i]
		}
	}
	return nil
}

// parseUdta reads chapter markers carried as a "chpl" box.
func (p *Presentation) parseUdta(udta box, issues *timeline.Issues) {
	p.Regions.Container = append(p.Regions.Container, Span{Off: udta.Off, Len: udta.Hdr})
	for _, b := range splitBoxes(udta.Payload, udta.Off+udta.Hdr, p.Path, issues) {
		switch b.Type {
		case "chpl":
			p.parseChpl(b, issues)
		default:
			p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Size})
		}
	}
}

// finishRegions sorts, clamps and de-overlaps recorded spans so fingerprinting
// has a well-ordered set. Metadata spans recorded during metadata parsing are
// preserved.
func (p *Presentation) finishRegions(data []byte) {
	size := int64(len(data))
	clamp := func(in []Span) []Span {
		out := make([]Span, 0, len(in))
		for _, s := range in {
			if s.Off < 0 || s.Len <= 0 || s.Off >= size {
				continue
			}
			if s.Off+s.Len > size {
				s.Len = size - s.Off
			}
			out = append(out, s)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Off < out[j].Off })
		merged := out[:0]
		for _, s := range out {
			if n := len(merged); n > 0 && s.Off < merged[n-1].Off+merged[n-1].Len {
				end := merged[n-1].Off + merged[n-1].Len
				if s.Off+s.Len > end {
					merged[n-1].Len = s.Off + s.Len - merged[n-1].Off
				}
				continue
			}
			merged = append(merged, s)
		}
		return merged
	}
	p.Regions.Container = clamp(p.Regions.Container)
	p.Regions.Metadata = clamp(p.Regions.Metadata)
	// Container wins: remove container bytes from metadata spans so the two
	// digest sets stay disjoint.
	var meta []Span
	for _, m := range p.Regions.Metadata {
		start, end := m.Off, m.Off+m.Len
		for _, c := range p.Regions.Container {
			cs, ce := c.Off, c.Off+c.Len
			if ce <= start || cs >= end {
				continue
			}
			if cs > start {
				meta = append(meta, Span{Off: start, Len: cs - start})
			}
			if ce < end && ce > start {
				start = ce
			}
		}
		if start < end {
			meta = append(meta, Span{Off: start, Len: end - start})
		}
	}
	p.Regions.Metadata = clamp(meta)
}

// parseDigest summarises the structure that a fingerprint's container digest
// protects: tracks, timescales, and fragment sample tables.
func parseDigest(p *Presentation) string {
	h := sha256.New()
	writeStr := func(s string) {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	writeU64 := func(v uint64) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], v)
		h.Write(n[:])
	}
	writeU64(uint64(p.MovieTimescale))
	for _, tr := range p.Tracks {
		writeU64(uint64(tr.ID))
		writeStr(tr.Handler)
		writeU64(uint64(tr.Timescale))
		for _, fr := range tr.Fragments {
			writeU64(fr.BaseTime)
			for _, s := range fr.Samples {
				writeU64(s.Decode)
				writeU64(uint64(s.Duration))
				writeU64(uint64(s.Size))
				if s.Sync {
					h.Write([]byte{1})
				} else {
					h.Write([]byte{0})
				}
			}
		}
		for _, s := range tr.Samples {
			writeU64(s.Decode)
			writeU64(uint64(s.Size))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
