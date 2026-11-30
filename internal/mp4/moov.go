package mp4

import (
	"io"

	gomp4 "github.com/abema/go-mp4"

	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

// trackMeta carries the per-track metadata discovered from moov.
type trackMeta struct {
	id        uint32
	kind      Kind
	handler   [4]byte
	timescale uint32
	name      string

	stts *gomp4.Stts
	ctts *gomp4.Ctts
	stss *gomp4.Stss
	stsz *gomp4.Stsz
	stsc *gomp4.Stsc
	stco *gomp4.Stco
	co64 *gomp4.Co64
}

// scanMoov parses a moov box and returns its tracks with progressive samples.
// It does not resolve fragmented samples; that is done per moof.
func scanMoov(r io.ReadSeeker, refs []boxRef, moov box, tb clock.Timebase, lim Limits) ([]Track, error) {
	var list mserr.List
	moovRef := findRef(refs, moov.off)
	if moovRef == nil {
		return nil, mserr.New(mserr.InvalidBox, "mp4.moov", "moov not found in box index").WithByte(moov.off)
	}
	trakRefs := childrenOfType(refs, *moovRef, "trak")
	if len(trakRefs) == 0 {
		return nil, mserr.New(mserr.InvalidBox, "mp4.moov", "moov has no tracks").WithByte(moov.off)
	}
	var metas []*trackMeta
	for _, tr := range trakRefs {
		meta, err := scanTrakMeta(r, refs, tr, lim)
		if err != nil {
			list.Add(err)
			continue
		}
		metas = append(metas, meta)
	}
	if list.Err() != nil {
		return nil, list.Err()
	}
	var tracks []Track
	for _, meta := range metas {
		// A fragmented file may leave the sample tables empty; those
		// tracks get their samples from moof boxes.
		if meta.stts == nil {
			tracks = append(tracks, Track{
				ID: meta.id, Kind: meta.kind, Handler: meta.handler,
				Timescale: meta.timescale, Name: meta.name,
			})
			continue
		}
		samples, err := buildProgressive(meta, tb, lim)
		if err != nil {
			list.Add(err)
			continue
		}
		tracks = append(tracks, Track{
			ID: meta.id, Kind: meta.kind, Handler: meta.handler,
			Timescale: meta.timescale, Name: meta.name, Samples: samples,
		})
	}
	return tracks, list.Err()
}

// scanTrakMeta reads the metadata and sample tables of one trak.
func scanTrakMeta(r io.ReadSeeker, refs []boxRef, trak boxRef, lim Limits) (*trackMeta, error) {
	var meta trackMeta
	var list mserr.List

	tkhdRef, ok := first(refs, trak, "tkhd")
	if !ok {
		return nil, mserr.New(mserr.InvalidBox, "mp4.trak", "trak has no tkhd").WithByte(trak.off)
	}
	var tkhd gomp4.Tkhd
	if err := unmarshalBox(r, tkhdRef, &tkhd); err != nil {
		return nil, err
	}
	meta.id = tkhd.TrackID

	mdiaRef, ok := first(refs, trak, "mdia")
	if !ok {
		return nil, mserr.New(mserr.InvalidBox, "mp4.trak", "track has no mdia").WithByte(trak.off)
	}
	hdlrRef, ok := first(refs, mdiaRef, "hdlr")
	if !ok {
		return nil, mserr.New(mserr.InvalidBox, "mp4.trak", "track %d has no hdlr", meta.id).WithByte(trak.off)
	}
	var hdlr gomp4.Hdlr
	if err := unmarshalBox(r, hdlrRef, &hdlr); err != nil {
		return nil, err
	}
	meta.handler = hdlr.HandlerType
	meta.kind = findKind(hdlr.HandlerType)
	meta.name = name(meta.kind, meta.id)

	mdhdRef, ok := first(refs, mdiaRef, "mdhd")
	if !ok {
		return nil, mserr.New(mserr.InvalidBox, "mp4.trak", "track %d has no mdhd", meta.id).WithByte(trak.off)
	}
	var mdhd gomp4.Mdhd
	if err := unmarshalBox(r, mdhdRef, &mdhd); err != nil {
		return nil, err
	}
	meta.timescale = mdhd.Timescale
	if meta.timescale == 0 {
		return nil, mserr.New(mserr.InvalidBox, "mp4.trak",
			"track %d has zero media timescale", meta.id).WithByte(mdhdRef.off)
	}

	minfRef, ok := first(refs, mdiaRef, "minf")
	if !ok {
		return nil, mserr.New(mserr.InvalidBox, "mp4.trak", "track has no minf").WithByte(trak.off)
	}
	stblRef, ok := first(refs, minfRef, "stbl")
	if !ok {
		return nil, mserr.New(mserr.InvalidBox, "mp4.trak", "track has no stbl").WithByte(trak.off)
	}
	read := func(typ string, dst gomp4.IBox) (bool, error) {
		ref, ok := first(refs, stblRef, typ)
		if !ok {
			return false, nil
		}
		return true, unmarshalBox(r, ref, dst)
	}

	var stts gomp4.Stts
	ok, err := read("stts", &stts)
	if err != nil {
		list.Add(err)
	} else if ok {
		meta.stts = &stts
	}
	var ctts gomp4.Ctts
	ok, err = read("ctts", &ctts)
	if err != nil {
		list.Add(err)
	} else if ok {
		meta.ctts = &ctts
	}
	var stss gomp4.Stss
	ok, err = read("stss", &stss)
	if err != nil {
		list.Add(err)
	} else if ok {
		meta.stss = &stss
	}
	var stsz gomp4.Stsz
	ok, err = read("stsz", &stsz)
	if err != nil {
		list.Add(err)
	} else if ok {
		meta.stsz = &stsz
	}
	var stsc gomp4.Stsc
	ok, err = read("stsc", &stsc)
	if err != nil {
		list.Add(err)
	} else if ok {
		meta.stsc = &stsc
	}
	var stco gomp4.Stco
	ok, err = read("stco", &stco)
	if err != nil {
		list.Add(err)
	} else if ok {
		meta.stco = &stco
	}
	var co64 gomp4.Co64
	ok, err = read("co64", &co64)
	if err != nil {
		list.Add(err)
	} else if ok {
		meta.co64 = &co64
	}
	if list.Err() != nil {
		return nil, list.Err()
	}
	return &meta, nil
}

// buildProgressive expands stts/ctts/stsc/stco into a frame list with byte
// offsets. Duration and composition deltas are converted exactly from the
// media timescale to canonical ticks.
func buildProgressive(meta *trackMeta, tb clock.Timebase, lim Limits) ([]Sample, error) {
	stts := meta.stts
	// Count in uint64 so a malicious stts cannot overflow the accumulator,
	// then bound the total against the scan limit before allocating.
	var total64 uint64
	for _, e := range stts.Entries {
		total64 += uint64(e.SampleCount)
		if lim.MaxSamples > 0 && total64 > uint64(lim.MaxSamples) {
			return nil, mserr.New(mserr.OutOfBounds, "mp4.samples",
				"track %d declares %d samples, over the scan limit", meta.id, total64).WithTrack(meta.name)
		}
	}
	total := int(total64)
	if total == 0 {
		return nil, nil
	}
	if meta.stsz != nil {
		if int(meta.stsz.SampleCount) != total {
			return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
				"track %d stsz count %d != stts count %d", meta.id, meta.stsz.SampleCount, total)
		}
	}
	offsets, err := sampleOffsets(meta, total)
	if err != nil {
		return nil, err
	}
	// Validate the sample-size table up front. A constant sample size
	// (stsz sample_size != 0) carries no per-sample entries; a variable one
	// carries exactly one entry per sample. Either form is valid; anything
	// else is a structural error.
	var constSize uint32
	hasSizes := false
	if meta.stsz != nil {
		hasSizes = true
		if meta.stsz.SampleSize != 0 {
			constSize = meta.stsz.SampleSize
		} else if len(meta.stsz.EntrySize) != total {
			return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
				"track %d stsz has %d entries for %d samples", meta.id, len(meta.stsz.EntrySize), total).WithTrack(meta.name)
		}
	}
	// Expand composition offsets per sample.
	compOff := make([]int64, total)
	if meta.ctts != nil {
		idx := 0
		for i, e := range meta.ctts.Entries {
			for k := uint32(0); k < e.SampleCount; k++ {
				if idx >= total {
					return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
						"track %d ctts has more entries than samples", meta.id)
				}
				compOff[idx] = meta.ctts.GetSampleOffset(i)
				idx++
			}
		}
		if idx != total {
			return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
				"track %d ctts covers %d of %d samples", meta.id, idx, total)
		}
	}
	keySet := map[int]bool{}
	if meta.stss != nil {
		for _, n := range meta.stss.SampleNumber {
			if n == 0 || int(n) > total {
				return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
					"track %d sync sample %d out of range 1..%d", meta.id, n, total)
			}
			keySet[int(n)] = true
		}
	}
	samples := make([]Sample, 0, total)
	var decodeTS int64 // in media timescale
	num := 1
	for _, e := range stts.Entries {
		for k := uint32(0); k < e.SampleCount; k++ {
			dur, err := tb.Convert(int64(e.SampleDelta), int64(meta.timescale))
			if err != nil {
				return nil, err
			}
			dec, err := tb.Convert(decodeTS, int64(meta.timescale))
			if err != nil {
				return nil, err
			}
			comp := dec
			if compOff[num-1] != 0 {
				off, err := tb.Convert(abs64(compOff[num-1]), int64(meta.timescale))
				if err != nil {
					return nil, err
				}
				if compOff[num-1] < 0 {
					off = -off
				}
				comp += off
			}
			if comp < 0 {
				return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
					"track %d sample %d has negative composition time %d", meta.id, num, comp).
					WithTrack(meta.name).WithTick(comp)
			}
			s := Sample{
				Number: num, Decode: dec, Composition: comp, Duration: dur,
				Keyframe: meta.stss == nil || keySet[num],
				Offset:   offsets[num-1],
			}
			if hasSizes {
				if constSize != 0 {
					s.Size = constSize
				} else {
					s.Size = meta.stsz.EntrySize[num-1]
				}
			}
			samples = append(samples, s)
			decodeTS += int64(e.SampleDelta)
			num++
		}
	}
	return samples, nil
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// sampleOffsets expands stsc/stco (or co64) into one byte offset per sample.
func sampleOffsets(meta *trackMeta, total int) ([]int64, error) {
	if total == 0 {
		return nil, nil
	}
	chunkCount := 0
	var chunkOffsets []uint64
	if meta.stco != nil {
		chunkCount = len(meta.stco.ChunkOffset)
		chunkOffsets = make([]uint64, chunkCount)
		for i, c := range meta.stco.ChunkOffset {
			chunkOffsets[i] = uint64(c)
		}
		if meta.co64 != nil {
			return nil, mserr.New(mserr.InvalidBox, "mp4.samples",
				"track %d has both stco and co64", meta.id)
		}
	} else if meta.co64 != nil {
		chunkCount = len(meta.co64.ChunkOffset)
		chunkOffsets = meta.co64.ChunkOffset
	} else {
		return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
			"track %d has samples but no chunk offsets", meta.id).WithTrack(meta.name)
	}
	if meta.stsc == nil || len(meta.stsc.Entries) == 0 {
		return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
			"track %d has samples but no stsc", meta.id).WithTrack(meta.name)
	}
	if meta.stsz == nil {
		return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
			"track %d has samples but no stsz", meta.id).WithTrack(meta.name)
	}
	// Per-chunk sample counts from stsc.
	samplesPerChunk := make([]uint32, chunkCount)
	entries := meta.stsc.Entries
	for i, e := range entries {
		if e.FirstChunk == 0 {
			return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
				"track %d stsc first_chunk is zero", meta.id).WithTrack(meta.name)
		}
		start := int(e.FirstChunk) - 1
		end := chunkCount
		if i+1 < len(entries) {
			end = int(entries[i+1].FirstChunk) - 1
		}
		if start >= chunkCount {
			return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
				"track %d stsc first_chunk %d exceeds chunk count %d", meta.id, e.FirstChunk, chunkCount).WithTrack(meta.name)
		}
		if end > chunkCount {
			end = chunkCount
		}
		for c := start; c < end; c++ {
			samplesPerChunk[c] = e.SamplesPerChunk
		}
	}
	// Sample sizes are either constant or one-per-sample; mirrors the
	// check in buildProgressive.
	sampleSize := func(i int) uint32 {
		if meta.stsz.SampleSize != 0 {
			return meta.stsz.SampleSize
		}
		if i < len(meta.stsz.EntrySize) {
			return meta.stsz.EntrySize[i]
		}
		return 0
	}
	offsets := make([]int64, 0, total)
	num := 0
	for c := 0; c < chunkCount && num < total; c++ {
		off := chunkOffsets[c]
		for k := uint32(0); k < samplesPerChunk[c] && num < total; k++ {
			offsets = append(offsets, int64(off))
			off += uint64(sampleSize(num))
			num++
		}
	}
	if num != total {
		return nil, mserr.New(mserr.InvalidSample, "mp4.samples",
			"track %d chunk tables cover %d of %d samples", meta.id, num, total).WithTrack(meta.name)
	}
	return offsets, nil
}

// findRef returns the ref at the given offset.
func findRef(refs []boxRef, off int64) *boxRef {
	for i := range refs {
		if refs[i].off == off {
			return &refs[i]
		}
	}
	return nil
}
