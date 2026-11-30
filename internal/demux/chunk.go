package demux

import (
	"github.com/abema/go-mp4"

	"mediarc/internal/media"
)

// readChunkLayout expands stsc + stco/co64 into one absolute offset per chunk
// and the sample count assigned to each chunk.
func readChunkLayout(sc *boxScanner, stbl *rawBox, tid uint32, sampleCount int) ([]uint64, []int, error) {
	var offsets []uint64
	if co64 := findFirst(stbl.Children, "co64"); co64 != nil {
		var c mp4.Co64
		if err := unmarshalBox(sc, *co64, &c); err != nil {
			return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, co64.Offset, err.Error())
		}
		if uint32(len(c.ChunkOffset)) != c.EntryCount {
			return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, co64.Offset, "co64 count mismatch")
		}
		offsets = append(offsets, c.ChunkOffset...)
	} else if stco := findFirst(stbl.Children, "stco"); stco != nil {
		var c mp4.Stco
		if err := unmarshalBox(sc, *stco, &c); err != nil {
			return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stco.Offset, err.Error())
		}
		if uint32(len(c.ChunkOffset)) != c.EntryCount {
			return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stco.Offset, "stco count mismatch")
		}
		for _, o := range c.ChunkOffset {
			offsets = append(offsets, uint64(o))
		}
	} else {
		return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stbl.Offset,
			"stbl missing stco/co64")
	}

	stsc := findFirst(stbl.Children, "stsc")
	if stsc == nil {
		return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stbl.Offset,
			"stbl missing stsc")
	}
	var sc2 mp4.Stsc
	if err := unmarshalBox(sc, *stsc, &sc2); err != nil {
		return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stsc.Offset, err.Error())
	}
	chunkCount := len(offsets)
	perChunk := make([]int, chunkCount)
	entry := 0
	for chunk := 0; chunk < chunkCount; chunk++ {
		// stsc FirstChunk is 1-based; advance while a later entry applies.
		for entry+1 < len(sc2.Entries) &&
			uint32(chunk+1) >= sc2.Entries[entry+1].FirstChunk {
			entry++
		}
		if chunk < len(sc2.Entries) && uint32(chunk+1) < sc2.Entries[entry].FirstChunk {
			return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stsc.Offset,
				"stsc first-chunk sequence does not start at chunk 1")
		}
		perChunk[chunk] = int(sc2.Entries[entry].SamplesPerChunk)
	}
	total := 0
	for _, n := range perChunk {
		total += n
	}
	if total != sampleCount {
		return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stsc.Offset,
			"stsc sample total disagrees with stsz")
	}
	return offsets, perChunk, nil
}

// readTiming expands stts into a per-sample DTS and duration array.
func readTiming(sc *boxScanner, stbl *rawBox, tid uint32, sampleCount int) ([]int64, []uint32, error) {
	stts := findFirst(stbl.Children, "stts")
	if stts == nil {
		return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stbl.Offset,
			"stbl missing stts")
	}
	var t mp4.Stts
	if err := unmarshalBox(sc, *stts, &t); err != nil {
		return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stts.Offset, err.Error())
	}
	dts := make([]int64, sampleCount)
	durations := make([]uint32, sampleCount)
	var clock, idx int64
	for _, e := range t.Entries {
		for k := uint32(0); k < e.SampleCount; k++ {
			if int(idx) >= sampleCount {
				return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stts.Offset,
					"stts declares more samples than stsz")
			}
			dts[idx] = clock
			durations[idx] = e.SampleDelta
			next, overflow := media.Add64(clock, int64(e.SampleDelta))
			if overflow {
				return nil, nil, media.NewErrorAt(media.StageParse, media.CodeOverflow, tid, stts.Offset,
					"DTS accumulation overflow")
			}
			clock = next
			idx++
		}
	}
	if int(idx) != sampleCount {
		return nil, nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stts.Offset,
			"stts covers fewer samples than stsz")
	}
	return dts, durations, nil
}

// readComposition expands ctts into per-sample composition offsets.
func readComposition(sc *boxScanner, stbl *rawBox, tid uint32, sampleCount int) ([]int64, error) {
	out := make([]int64, sampleCount)
	ctts := findFirst(stbl.Children, "ctts")
	if ctts == nil {
		return out, nil
	}
	var c mp4.Ctts
	if err := unmarshalBox(sc, *ctts, &c); err != nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, ctts.Offset, err.Error())
	}
	idx := 0
	for _, e := range c.Entries {
		for k := uint32(0); k < e.SampleCount; k++ {
			if idx >= sampleCount {
				return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, ctts.Offset,
					"ctts declares more samples than stsz")
			}
			if c.Version == 1 {
				out[idx] = int64(e.SampleOffsetV1)
			} else {
				out[idx] = int64(e.SampleOffsetV0)
			}
			idx++
		}
	}
	return out, nil
}

// readSync returns a per-sample keyframe flag. Without stss every sample is a
// sync sample (the ISO-BMFF default).
func readSync(sc *boxScanner, stbl *rawBox, tid uint32, sampleCount int) ([]bool, error) {
	out := make([]bool, sampleCount)
	stss := findFirst(stbl.Children, "stss")
	if stss == nil {
		for i := range out {
			out[i] = true
		}
		return out, nil
	}
	var s mp4.Stss
	if err := unmarshalBox(sc, *stss, &s); err != nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stss.Offset, err.Error())
	}
	for _, num := range s.SampleNumber { // 1-based
		if num == 0 || int(num) > sampleCount {
			return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stss.Offset,
				"stss sample number out of range")
		}
		out[num-1] = true
	}
	return out, nil
}
