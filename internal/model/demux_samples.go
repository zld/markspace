package model

import (
	"io"

	mp4 "github.com/abema/go-mp4"
)

// expandSamples turns the stbl sample tables into per-sample Sample records,
// validating every declared offset/size against the mdat span and hashing the
// compressed payload. Any inconsistency is reported with a stable code and
// the offending table's input offset.
func expandSamples(r io.ReadSeeker, t *Track, stbl, mdat *rawBox, fileSize int64) error {
	if mdat == nil {
		return NewFault(CodeBadBox, StageDemux, stbl.Offset, "no mdat box for track %d", t.TrackID).WithTrack(t.TrackID)
	}
	mdatStart, mdatEnd := mdat.payloadOffset(), mdat.end()

	// stsz -> sizes
	stszBox := findChild(stbl, "stsz")
	if stszBox == nil {
		return tableFault(stbl, "stsz", t, "missing stsz table")
	}
	var stsz mp4.Stsz
	if err := readLeaf(r, stszBox, &stsz); err != nil {
		return err
	}
	n := int(stsz.SampleCount)
	if n > MaxSamples {
		return tableFault(stbl, "stsz", t, "sample count %d exceeds limit", n)
	}
	sizes := make([]uint64, n)
	if stsz.SampleSize != 0 {
		for i := range sizes {
			sizes[i] = uint64(stsz.SampleSize)
		}
	} else {
		if len(stsz.EntrySize) != n {
			return tableFault(stbl, "stsz", t, "entry_size length %d != sample_count %d", len(stsz.EntrySize), n)
		}
		for i, s := range stsz.EntrySize {
			sizes[i] = uint64(s)
		}
	}

	// stsc -> samples-per-chunk expansion
	stscBox := findChild(stbl, "stsc")
	if stscBox == nil {
		return tableFault(stbl, "stsc", t, "missing stsc table")
	}
	var stsc mp4.Stsc
	if err := readLeaf(r, stscBox, &stsc); err != nil {
		return err
	}
	chunkSamples, err := expandStsc(&stsc, n, stbl, t)
	if err != nil {
		return err
	}

	// stco / co64 -> chunk offsets
	var offsets []int64
	if co64 := findChild(stbl, "co64"); co64 != nil {
		var box mp4.Co64
		if err := readLeaf(r, co64, &box); err != nil {
			return err
		}
		if int(box.EntryCount) != len(chunkSamples) {
			return tableFault(stbl, "co64", t, "chunk count %d != stsc chunks %d", box.EntryCount, len(chunkSamples))
		}
		offsets = make([]int64, box.EntryCount)
		for i, v := range box.ChunkOffset {
			offsets[i] = int64(v)
		}
	} else {
		stcoBox := findChild(stbl, "stco")
		if stcoBox == nil {
			return tableFault(stbl, "stco", t, "missing stco/co64 table")
		}
		var box mp4.Stco
		if err := readLeaf(r, stcoBox, &box); err != nil {
			return err
		}
		if int(box.EntryCount) != len(chunkSamples) {
			return tableFault(stbl, "stco", t, "chunk count %d != stsc chunks %d", box.EntryCount, len(chunkSamples))
		}
		offsets = make([]int64, box.EntryCount)
		for i, v := range box.ChunkOffset {
			offsets[i] = int64(v)
		}
	}

	// stts -> dts + durations
	sttsBox := findChild(stbl, "stts")
	if sttsBox == nil {
		return tableFault(stbl, "stts", t, "missing stts table")
	}
	var stts mp4.Stts
	if err := readLeaf(r, sttsBox, &stts); err != nil {
		return err
	}
	dts, durs, err := expandStts(&stts, n, stbl, t)
	if err != nil {
		return err
	}

	// ctts (optional) -> composition offsets, supports negative v1 offsets
	pto := make([]int64, n)
	if cttsBox := findChild(stbl, "ctts"); cttsBox != nil {
		var ctts mp4.Ctts
		if err := readLeaf(r, cttsBox, &ctts); err != nil {
			return err
		}
		var count uint32
		for _, e := range ctts.Entries {
			count += e.SampleCount
		}
		if int(count) != n {
			return tableFault(stbl, "ctts", t, "ctts samples %d != %d", count, n)
		}
		idx := 0
		for ei, e := range ctts.Entries {
			off := ctts.GetSampleOffset(ei)
			for k := uint32(0); k < e.SampleCount; k++ {
				if idx >= n {
					return tableFault(stbl, "ctts", t, "ctts overruns sample count")
				}
				pto[idx] = off
				idx++
			}
		}
	}

	// stss (video only, optional) -> sync sample set
	sync := make([]bool, n)
	if t.MediaType == MediaAudio {
		for i := range sync {
			sync[i] = true
		}
	} else {
		if stssBox := findChild(stbl, "stss"); stssBox != nil {
			var stss mp4.Stss
			if err := readLeaf(r, stssBox, &stss); err != nil {
				return err
			}
			for _, num := range stss.SampleNumber {
				if num == 0 || int(num) > n {
					return tableFault(stbl, "stss", t, "sync sample number %d out of range [1,%d]", num, n)
				}
				sync[num-1] = true
			}
		} else {
			for i := range sync {
				sync[i] = true
			}
		}
	}

	samples := make([]Sample, 0, n)
	idx := 0
	for ci, chunkOff := range offsets {
		cur := chunkOff
		for k := 0; k < chunkSamples[ci]; k++ {
			if idx >= n {
				return tableFault(stbl, "stsc", t, "chunks address more than %d samples", n)
			}
			sz := int64(sizes[idx])
			// Bounds check: every payload must lie fully inside mdat.
			if cur < mdatStart || cur < 0 || sz < 0 || cur+sz > mdatEnd || cur+sz > fileSize {
				return NewFault(CodeSampleTable, StageDemux, stbl.Offset,
					"sample %d offset=%d size=%d outside mdat [%d,%d)",
					idx, cur, sz, mdatStart, mdatEnd).WithTrack(t.TrackID)
			}
			h, err := hashSample(r, cur, sz)
			if err != nil {
				return AsFault(err).WithTrack(t.TrackID)
			}
			samples = append(samples, Sample{
				Index: idx, DTS: dts[idx], PTSOffset: pto[idx], Duration: durs[idx],
				DataOffset: cur, Size: uint64(sz), PayloadSHA256: h, IsSync: sync[idx],
			})
			cur += sz
			idx++
		}
	}
	if idx != n {
		return tableFault(stbl, "stsc", t, "chunks address %d samples, stsz declares %d", idx, n)
	}
	t.Samples = samples
	return nil
}

func tableFault(stbl *rawBox, name string, t *Track, format string, args ...any) error {
	b := findChild(stbl, name)
	off := stbl.Offset
	if b != nil {
		off = b.Offset
	}
	return NewFault(CodeSampleTable, StageDemux, off, name+": "+format, args...).WithTrack(t.TrackID)
}

func expandStsc(stsc *mp4.Stsc, n int, stbl *rawBox, t *Track) ([]int, error) {
	if len(stsc.Entries) == 0 {
		return nil, tableFault(stbl, "stsc", t, "empty stsc")
	}
	var perChunk []int
	total := 0
	first := stsc.Entries[0].FirstChunk
	if first != 1 {
		return nil, tableFault(stbl, "stsc", t, "first chunk must be 1, got %d", first)
	}
	for i, e := range stsc.Entries {
		var chunkCount uint32
		if i+1 < len(stsc.Entries) {
			next := stsc.Entries[i+1].FirstChunk
			if next <= e.FirstChunk {
				return nil, tableFault(stbl, "stsc", t, "non-monotonic first_chunk at entry %d", i)
			}
			chunkCount = next - e.FirstChunk
		} else {
			// unknown total chunks; bound by sample count defensively
			chunkCount = uint32(n)
		}
		for c := uint32(0); c < chunkCount; c++ {
			perChunk = append(perChunk, int(e.SamplesPerChunk))
			total += int(e.SamplesPerChunk)
			if total > n {
				return nil, tableFault(stbl, "stsc", t, "sample count exceeds stsz count %d", n)
			}
			if i+1 == len(stsc.Entries) && total == n {
				break
			}
		}
		if total == n {
			break
		}
	}
	if total != n {
		return nil, tableFault(stbl, "stsc", t, "expanded %d samples, want %d", total, n)
	}
	return perChunk, nil
}

func expandStts(stts *mp4.Stts, n int, stbl *rawBox, t *Track) ([]int64, []uint64, error) {
	dts := make([]int64, n)
	durs := make([]uint64, n)
	idx := 0
	var clock int64
	for _, e := range stts.Entries {
		for k := uint32(0); k < e.SampleCount; k++ {
			if idx >= n {
				return nil, nil, tableFault(stbl, "stts", t, "more samples than stsz count %d", n)
			}
			dts[idx] = clock
			durs[idx] = uint64(e.SampleDelta)
			clock += int64(e.SampleDelta)
			idx++
		}
	}
	if idx != n {
		return nil, nil, tableFault(stbl, "stts", t, "covers %d samples, want %d", idx, n)
	}
	return dts, durs, nil
}
