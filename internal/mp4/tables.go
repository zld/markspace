package mp4

import (
	"fmt"

	"medialab/internal/clock"
)

// Sample is one media sample.
type Sample struct {
	// Index is the zero-based sample number in decode order.
	Index int
	// Offset is the absolute byte offset of the sample in the file.
	Offset int64
	// Size is the sample size in bytes.
	Size int64
	// DTS is the decode timestamp in track ticks.
	DTS int64
	// CTS is the composition timestamp in track ticks.
	CTS int64
	// Duration is the sample duration in track ticks.
	Duration int64
	// Sync reports whether the sample is a decodable random-access point.
	Sync bool
}

// TimeEntry is one stts run-length entry.
type TimeEntry struct {
	SampleCount uint32
	SampleDelta uint32
}

// CompositionEntry is one ctts run-length entry.
type CompositionEntry struct {
	SampleCount       uint32
	CompositionOffset int64
}

// ChunkSampleEntry is one stsc entry.
type ChunkSampleEntry struct {
	FirstChunk             uint32
	SamplesPerChunk        uint32
	SampleDescriptionIndex uint32
}

// SampleSizeTable mirrors stsz: either one fixed size for every sample or
// an explicit size per sample.
type SampleSizeTable struct {
	SampleCount uint32
	FixedSize   uint32
	Sizes       []uint32
}

// TableOffsets carries the absolute byte offsets of the sample-table boxes
// so every validation failure can be located in the file.
type TableOffsets struct {
	Stts int64
	Ctts int64
	Stsc int64
	Stsz int64
	Stco int64
	Stss int64
}

// TableInput is the declarative content of a track's sample tables.
type TableInput struct {
	TrackID      uint32
	Sizes        SampleSizeTable
	Times        []TimeEntry
	Compositions []CompositionEntry
	ChunkMap     []ChunkSampleEntry
	ChunkOffsets []uint64
	SyncSamples  []uint32 // 1-based sample numbers
	// HasStss reports that a sync-sample table was present. Only then does
	// SyncSamples speak for the track; an absent table means every sample
	// is a random-access point, while a present but empty table means none
	// is (a malformed file the index will then reject).
	HasStss                bool
	SampleDescriptionCount uint32
	FileSize               int64
	Limits                 Limits
	Offsets                TableOffsets
}

func (in TableInput) errAt(offset int64, op string, err error) error {
	return clock.Wrap(in.TrackID, offset, clock.StageParse, op, err)
}

func (in TableInput) checkEntries(kind string, n int, limit int) error {
	if limit > 0 && n > limit {
		return fmt.Errorf("%s has %d entries, limit %d", kind, n, limit)
	}
	return nil
}

// BuildSamples expands the run-length sample tables into concrete samples,
// validating counts, chunk mapping, byte ranges and time arithmetic.
func BuildSamples(in TableInput) (samples []Sample, chunks int, err error) {
	if in.Limits.MaxTableEntries > 0 {
		for _, c := range []struct {
			kind string
			n    int
			off  int64
		}{
			{"stts", len(in.Times), in.Offsets.Stts},
			{"ctts", len(in.Compositions), in.Offsets.Ctts},
			{"stsc", len(in.ChunkMap), in.Offsets.Stsc},
			{"stsz", len(in.Sizes.Sizes), in.Offsets.Stsz},
			{"stco", len(in.ChunkOffsets), in.Offsets.Stco},
			{"stss", len(in.SyncSamples), in.Offsets.Stss},
		} {
			if err := in.checkEntries(c.kind, c.n, in.Limits.MaxTableEntries); err != nil {
				return nil, 0, in.errAt(c.off, c.kind, err)
			}
		}
	}

	count := int64(in.Sizes.SampleCount)
	if count < 0 || count > int64(^uint32(0)) {
		return nil, 0, in.errAt(in.Offsets.Stsz, "stsz", fmt.Errorf("invalid sample count %d", count))
	}
	if in.Limits.MaxSamples > 0 && count > int64(in.Limits.MaxSamples) {
		return nil, 0, in.errAt(in.Offsets.Stsz, "stsz",
			fmt.Errorf("sample count %d exceeds limit %d", count, in.Limits.MaxSamples))
	}
	if in.Sizes.FixedSize == 0 && int64(len(in.Sizes.Sizes)) != count {
		return nil, 0, in.errAt(in.Offsets.Stsz, "stsz",
			fmt.Errorf("size table has %d entries for %d samples (truncated table)",
				len(in.Sizes.Sizes), count))
	}

	// Expand stts and verify it covers every sample exactly once.
	durations := make([]uint32, 0, count)
	var timed uint64
	for i, e := range in.Times {
		if e.SampleCount == 0 && e.SampleDelta == 0 {
			return nil, 0, in.errAt(in.Offsets.Stts, "stts",
				fmt.Errorf("entry %d is empty", i))
		}
		timed += uint64(e.SampleCount)
		if timed > uint64(count) {
			return nil, 0, in.errAt(in.Offsets.Stts, "stts",
				fmt.Errorf("timing table covers more than %d samples (truncated or mismatched table)", count))
		}
		for j := uint32(0); j < e.SampleCount; j++ {
			durations = append(durations, e.SampleDelta)
		}
	}
	if timed != uint64(count) {
		return nil, 0, in.errAt(in.Offsets.Stts, "stts",
			fmt.Errorf("timing table covers %d of %d samples (truncated table)", timed, count))
	}

	comps, err := in.expandComposition(int(count))
	if err != nil {
		return nil, 0, err
	}

	chunkDesc, err := in.expandChunks(int(count))
	if err != nil {
		return nil, 0, err
	}

	syncSet, err := in.expandSync(int(count))
	if err != nil {
		return nil, 0, err
	}

	samples = make([]Sample, 0, count)
	var dts int64
	var sampleNo int
	for chunkIdx, desc := range chunkDesc {
		chunkOffset := int64(in.ChunkOffsets[chunkIdx])
		cursor := chunkOffset
		for j := uint32(0); j < desc.samplesPerChunk; j++ {
			if sampleNo >= int(count) {
				return nil, 0, in.errAt(in.Offsets.Stco, "stco",
					fmt.Errorf("chunk mapping produces more than %d samples", count))
			}
			size := int64(in.Sizes.FixedSize)
			if in.Sizes.FixedSize == 0 {
				size = int64(in.Sizes.Sizes[sampleNo])
			}
			if size <= 0 {
				return nil, 0, in.errAt(cursor, "sample",
					fmt.Errorf("sample %d has non-positive size %d", sampleNo, size))
			}
			end, err := clock.AddInt64(cursor, size)
			if err != nil {
				return nil, 0, in.errAt(cursor, "sample",
					fmt.Errorf("sample %d byte range overflows: %w", sampleNo, err))
			}
			if in.FileSize > 0 && (cursor < 0 || end > in.FileSize) {
				return nil, 0, in.errAt(cursor, "sample",
					fmt.Errorf("sample %d range [%d,%d) is outside file size %d",
						sampleNo, cursor, end, in.FileSize))
			}
			cttsOffset := int64(0)
			if comps != nil {
				cttsOffset = comps[sampleNo]
			}
			cts, err := clock.AddInt64(dts, cttsOffset)
			if err != nil {
				return nil, 0, in.errAt(in.Offsets.Ctts, "ctts",
					fmt.Errorf("sample %d composition time overflows: %w", sampleNo, err))
			}
			samples = append(samples, Sample{
				Index:    sampleNo,
				Offset:   cursor,
				Size:     size,
				DTS:      dts,
				CTS:      cts,
				Duration: int64(durations[sampleNo]),
				Sync:     syncSet == nil || syncSet[sampleNo],
			})
			cursor = end
			next, err := clock.AddInt64(dts, int64(durations[sampleNo]))
			if err != nil {
				return nil, 0, in.errAt(in.Offsets.Stts, "stts",
					fmt.Errorf("sample %d decode time overflows: %w", sampleNo, err))
			}
			dts = next
			sampleNo++
		}
	}
	if sampleNo != int(count) {
		return nil, 0, in.errAt(in.Offsets.Stco, "stco",
			fmt.Errorf("chunk mapping covers %d of %d samples (truncated table)", sampleNo, count))
	}
	return samples, len(chunkDesc), nil
}

type chunkDescriptor struct {
	samplesPerChunk uint32
	description     uint32
}

func (in TableInput) expandChunks(count int) ([]chunkDescriptor, error) {
	if count > 0 && len(in.ChunkOffsets) == 0 {
		return nil, in.errAt(in.Offsets.Stco, "stco",
			fmt.Errorf("%d samples but no chunk offsets", count))
	}
	if in.Limits.MaxChunks > 0 && len(in.ChunkOffsets) > in.Limits.MaxChunks {
		return nil, in.errAt(in.Offsets.Stco, "stco",
			fmt.Errorf("chunk count %d exceeds limit %d", len(in.ChunkOffsets), in.Limits.MaxChunks))
	}
	if len(in.ChunkOffsets) > 0 && len(in.ChunkMap) == 0 {
		return nil, in.errAt(in.Offsets.Stsc, "stsc",
			fmt.Errorf("%d chunks but no chunk mapping", len(in.ChunkOffsets)))
	}
	desc := make([]chunkDescriptor, len(in.ChunkOffsets))
	for i, e := range in.ChunkMap {
		if e.FirstChunk == 0 {
			return nil, in.errAt(in.Offsets.Stsc, "stsc",
				fmt.Errorf("entry %d has first_chunk 0", i))
		}
		if e.SamplesPerChunk == 0 {
			return nil, in.errAt(in.Offsets.Stsc, "stsc",
				fmt.Errorf("entry %d has zero samples per chunk", i))
		}
		if i > 0 && e.FirstChunk <= in.ChunkMap[i-1].FirstChunk {
			return nil, in.errAt(in.Offsets.Stsc, "stsc",
				fmt.Errorf("entry %d first_chunk %d is not increasing", i, e.FirstChunk))
		}
		if in.SampleDescriptionCount > 0 && e.SampleDescriptionIndex == 0 {
			return nil, in.errAt(in.Offsets.Stsc, "stsc",
				fmt.Errorf("entry %d has sample description index 0", i))
		}
		if in.SampleDescriptionCount > 0 && e.SampleDescriptionIndex > in.SampleDescriptionCount {
			return nil, in.errAt(in.Offsets.Stsc, "stsc",
				fmt.Errorf("entry %d sample description index %d exceeds %d entries",
					i, e.SampleDescriptionIndex, in.SampleDescriptionCount))
		}
	}
	if len(in.ChunkMap) > 0 && in.ChunkMap[0].FirstChunk != 1 {
		return nil, in.errAt(in.Offsets.Stsc, "stsc",
			fmt.Errorf("first chunk mapping starts at %d, expected 1", in.ChunkMap[0].FirstChunk))
	}
	for i, e := range in.ChunkMap {
		if int(e.FirstChunk) > len(desc) {
			return nil, in.errAt(in.Offsets.Stsc, "stsc",
				fmt.Errorf("entry %d first_chunk %d exceeds chunk count %d",
					i, e.FirstChunk, len(desc)))
		}
		end := len(desc)
		if i+1 < len(in.ChunkMap) {
			end = int(in.ChunkMap[i+1].FirstChunk) - 1
		}
		for c := int(e.FirstChunk) - 1; c < end; c++ {
			desc[c] = chunkDescriptor{samplesPerChunk: e.SamplesPerChunk, description: e.SampleDescriptionIndex}
		}
	}
	return desc, nil
}

func (in TableInput) expandComposition(count int) ([]int64, error) {
	if len(in.Compositions) == 0 {
		return nil, nil
	}
	out := make([]int64, 0, count)
	var covered uint64
	for i, e := range in.Compositions {
		if e.SampleCount == 0 {
			return nil, in.errAt(in.Offsets.Ctts, "ctts", fmt.Errorf("entry %d is empty", i))
		}
		covered += uint64(e.SampleCount)
		if covered > uint64(count) {
			return nil, in.errAt(in.Offsets.Ctts, "ctts",
				fmt.Errorf("composition table covers more than %d samples", count))
		}
		for j := uint32(0); j < e.SampleCount; j++ {
			out = append(out, e.CompositionOffset)
		}
	}
	if covered != uint64(count) {
		return nil, in.errAt(in.Offsets.Ctts, "ctts",
			fmt.Errorf("composition table covers %d of %d samples (truncated table)", covered, count))
	}
	return out, nil
}

func (in TableInput) expandSync(count int) ([]bool, error) {
	if !in.HasStss {
		return nil, nil
	}
	if len(in.SyncSamples) == 0 {
		return make([]bool, count), nil
	}
	set := make([]bool, count)
	prev := uint32(0)
	for i, n := range in.SyncSamples {
		if n == 0 || int(n) > count {
			return nil, in.errAt(in.Offsets.Stss, "stss",
				fmt.Errorf("entry %d references sample %d outside 1..%d", i, n, count))
		}
		if n <= prev {
			return nil, in.errAt(in.Offsets.Stss, "stss",
				fmt.Errorf("entry %d sample %d is not increasing", i, n))
		}
		prev = n
		set[n-1] = true
	}
	return set, nil
}
