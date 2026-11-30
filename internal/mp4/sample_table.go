package mp4

import (
	gomp4 "github.com/abema/go-mp4"

	"rtpregress/internal/fault"
)

// tableBox is one raw sample-table box collected during the walk.
type tableBox struct {
	bType string
	box   gomp4.IBox
}

// collector accumulates sample-table boxes per track id during one walk.
type collector struct {
	raw map[uint32][]tableBox
}

// expandSamples combines stts/stsc/stsz/stco (or co64) into per-sample
// offsets, sizes and decode timestamps.
func expandSamples(path string, trackID uint32, tables []tableBox) ([]Sample, error) {
	var stts *gomp4.Stts
	var stsc *gomp4.Stsc
	var stsz *gomp4.Stsz
	var chunks []uint64
	for _, t := range tables {
		switch b := t.box.(type) {
		case *gomp4.Stts:
			stts = b
		case *gomp4.Stsc:
			stsc = b
		case *gomp4.Stsz:
			stsz = b
		case *gomp4.Stco:
			for _, o := range b.ChunkOffset {
				chunks = append(chunks, uint64(o))
			}
		case *gomp4.Co64:
			chunks = append(chunks, b.ChunkOffset...)
		}
	}
	missing := func(what string) error {
		return fault.New(fault.CodeManifest, StageParse, path, -1,
			"track %d missing %s box", trackID, what).WithTrack(trackID)
	}
	if stts == nil {
		return nil, missing("stts")
	}
	if stsc == nil {
		return nil, missing("stsc")
	}
	if stsz == nil {
		return nil, missing("stsz")
	}
	if len(chunks) == 0 {
		return nil, missing("stco")
	}

	sizes := stsz.EntrySize
	if stsz.SampleSize != 0 { // constant-size table
		sizes = make([]uint32, stsz.SampleCount)
		for i := range sizes {
			sizes[i] = stsz.SampleSize
		}
	}
	if uint32(len(sizes)) != stsz.SampleCount {
		return nil, fault.New(fault.CodeManifest, StageParse, path, -1,
			"track %d stsz count %d but %d entries", trackID, stsz.SampleCount, len(sizes)).
			WithTrack(trackID)
	}

	// Decode timestamps from stts.
	dts := make([]uint64, 0, len(sizes))
	var cur uint64
	for _, e := range stts.Entries {
		for i := uint32(0); i < e.SampleCount; i++ {
			dts = append(dts, cur)
			cur += uint64(e.SampleDelta)
		}
	}
	if len(dts) != len(sizes) {
		return nil, fault.New(fault.CodeManifest, StageParse, path, -1,
			"track %d stts expands to %d samples, stsz says %d", trackID, len(dts), len(sizes)).
			WithTrack(trackID)
	}

	// Assign samples to chunks via stsc.
	samples := make([]Sample, 0, len(sizes))
	next := 0 // next sample index to place
	for ci, chunkOff := range chunks {
		spc := samplesPerChunk(stsc, uint32(ci)+1)
		off := chunkOff
		for j := uint32(0); j < spc && next < len(sizes); j++ {
			samples = append(samples, Sample{
				Index:  uint32(next),
				Offset: int64(off),
				Size:   sizes[next],
				DTS:    dts[next],
			})
			off += uint64(sizes[next])
			next++
		}
	}
	if next != len(sizes) {
		return nil, fault.New(fault.CodeManifest, StageParse, path, -1,
			"track %d stsc/stco place %d of %d samples", trackID, next, len(sizes)).
			WithTrack(trackID)
	}
	return samples, nil
}

// samplesPerChunk resolves the stsc run covering chunk (1-based).
func samplesPerChunk(stsc *gomp4.Stsc, chunk uint32) uint32 {
	spc := uint32(0)
	for _, e := range stsc.Entries {
		if e.FirstChunk <= chunk {
			spc = e.SamplesPerChunk
		}
	}
	return spc
}
