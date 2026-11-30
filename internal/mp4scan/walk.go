package mp4scan

import (
	"github.com/abema/go-mp4"

	"mediakernel/internal/fault"
)

// trakCollector accumulates the raw sample-table boxes while walking trak.
type trakCollector struct {
	track       *Track
	sttsEntries []mp4.SttsEntry
	stscEntries []mp4.StscEntry
	sizes       []uint32
	constSize   uint32
	chunks      []uint64
}

// walkTrak descends the trak hierarchy (trak -> mdia -> minf -> stbl) and
// expands the sample tables into per-sample records.
func (s *scanCtx) walkTrak(trak *boxHeader) error {
	col := &trakCollector{track: &Track{Keyframes: map[uint32]bool{}}}
	err := s.walkChildren(trak.offset+trak.headerSize, trak.offset+trak.size,
		func(h *boxHeader) error {
			switch h.boxType {
			case mp4.BoxTypeTkhd():
				var tkhd mp4.Tkhd
				if err := s.unmarshal(h, &tkhd); err != nil {
					return err
				}
				col.track.ID = tkhd.TrackID
			case mp4.BoxTypeMdia():
				return s.walkMdia(h, col)
			}
			return nil
		})
	if err != nil {
		return err
	}
	t := col.track
	if t.ID == 0 {
		return fault.New(fault.CodeCorruptBox, "trak without tkhd track id").
			AtOffset(int64(trak.offset))
	}
	for _, existing := range s.c.Tracks {
		if existing.ID == t.ID {
			return fault.New(fault.CodeDuplicateTrack,
				"track id %d appears twice", t.ID).AtTrack(t.ID)
		}
	}
	samples, ferr := expandSamples(t, col.sttsEntries, col.stscEntries,
		col.sizes, col.constSize, col.chunks)
	if ferr != nil {
		return ferr.AtOffset(int64(trak.offset))
	}
	t.Samples = samples
	s.c.Tracks = append(s.c.Tracks, t)
	return nil
}

func (s *scanCtx) walkMdia(mdia *boxHeader, col *trakCollector) error {
	return s.walkChildren(mdia.offset+mdia.headerSize, mdia.offset+mdia.size,
		func(h *boxHeader) error {
			switch h.boxType {
			case mp4.BoxTypeMdhd():
				var mdhd mp4.Mdhd
				if err := s.unmarshal(h, &mdhd); err != nil {
					return err
				}
				col.track.Timescale = mdhd.Timescale
				col.track.DurationTicks = mdhd.GetDuration()
				if col.track.Timescale == 0 {
					return fault.New(fault.CodeCorruptBox,
						"mdhd has zero timescale").AtOffset(int64(h.offset))
				}
			case mp4.BoxTypeHdlr():
				var hdlr mp4.Hdlr
				if err := s.unmarshal(h, &hdlr); err != nil {
					return err
				}
				col.track.Handler = string(hdlr.HandlerType[:])
			case mp4.BoxTypeMinf():
				return s.walkChildren(h.offset+h.headerSize, h.offset+h.size,
					func(h2 *boxHeader) error {
						if h2.boxType == mp4.BoxTypeStbl() {
							return s.walkStbl(h2, col)
						}
						return nil
					})
			}
			return nil
		})
}

// walkStbl collects the five sample-table boxes from the flat stbl level.
func (s *scanCtx) walkStbl(stbl *boxHeader, col *trakCollector) error {
	return s.walkChildren(stbl.offset+stbl.headerSize, stbl.offset+stbl.size,
		func(h *boxHeader) error {
			switch h.boxType {
			case mp4.BoxTypeStts():
				var box mp4.Stts
				if err := s.unmarshal(h, &box); err != nil {
					return err
				}
				col.sttsEntries = box.Entries
			case mp4.BoxTypeStsc():
				var box mp4.Stsc
				if err := s.unmarshal(h, &box); err != nil {
					return err
				}
				col.stscEntries = box.Entries
			case mp4.BoxTypeStsz():
				var box mp4.Stsz
				if err := s.unmarshal(h, &box); err != nil {
					return err
				}
				if box.SampleSize != 0 {
					col.constSize = box.SampleSize
				} else {
					col.sizes = box.EntrySize
				}
			case mp4.BoxTypeStco():
				var box mp4.Stco
				if err := s.unmarshal(h, &box); err != nil {
					return err
				}
				col.chunks = make([]uint64, len(box.ChunkOffset))
				for i, v := range box.ChunkOffset {
					col.chunks[i] = uint64(v)
				}
			case mp4.BoxTypeCo64():
				var box mp4.Co64
				if err := s.unmarshal(h, &box); err != nil {
					return err
				}
				col.chunks = box.ChunkOffset
			case mp4.BoxTypeStss():
				var box mp4.Stss
				if err := s.unmarshal(h, &box); err != nil {
					return err
				}
				for _, n := range box.SampleNumber {
					if n == 0 {
						return fault.New(fault.CodeCorruptBox,
							"stss contains zero sample number").AtOffset(int64(h.offset))
					}
					col.track.Keyframes[n] = true
				}
			}
			return nil
		})
}

// expandSamples turns the stts/stsc/stsz/stco tables into flat samples.
func expandSamples(t *Track, stts []mp4.SttsEntry, stsc []mp4.StscEntry,
	sizes []uint32, constSize uint32, chunks []uint64) ([]Sample, *fault.Error) {
	if len(chunks) == 0 {
		return nil, fault.New(fault.CodeCorruptBox, "track %d has no chunk offsets", t.ID)
	}
	// Sample count comes from stts; every other table must agree.
	var total uint32
	for _, e := range stts {
		total += e.SampleCount
	}
	if total == 0 {
		return nil, fault.New(fault.CodeEmptyRange, "track %d has zero samples", t.ID)
	}
	if constSize == 0 && uint32(len(sizes)) != total {
		return nil, fault.New(fault.CodeCorruptBox,
			"stsz entry count %d != stts sample count %d", len(sizes), total)
	}
	out := make([]Sample, total)
	// DTS from stts (cumulative ticks).
	var dts uint64
	for i := uint32(0); i < total; i++ {
		out[i].Number = i + 1
		out[i].TrackID = t.ID
		out[i].DTSStart = dts
		out[i].Keyframe = t.Keyframes[i+1]
		delta, ferr := sttsDeltaAt(stts, i)
		if ferr != nil {
			return nil, ferr
		}
		dts += uint64(delta)
		out[i].DTSEnd = dts
	}
	perChunk, ferr := samplesPerChunk(stsc, uint32(len(chunks)))
	if ferr != nil {
		return nil, ferr
	}
	sampleIdx := uint32(0)
	for ci, chunkOff := range chunks {
		cur := chunkOff
		for k := uint32(0); k < perChunk[ci]; k++ {
			if sampleIdx >= total {
				return nil, fault.New(fault.CodeCorruptBox,
					"stsc yields more samples than stts on track %d", t.ID)
			}
			size := constSize
			if size == 0 {
				size = sizes[sampleIdx]
			}
			if size == 0 {
				return nil, fault.New(fault.CodeCorruptBox,
					"zero-size sample %d on track %d", sampleIdx+1, t.ID)
			}
			out[sampleIdx].FileOffset = cur
			out[sampleIdx].Size = size
			cur += uint64(size)
			sampleIdx++
		}
	}
	if sampleIdx != total {
		return nil, fault.New(fault.CodeCorruptBox,
			"stsc yields %d samples, stts expects %d", sampleIdx, total)
	}
	return out, nil
}

// sttsDeltaAt returns the delta of the i-th sample by walking run entries.
func sttsDeltaAt(stts []mp4.SttsEntry, i uint32) (uint32, *fault.Error) {
	var base uint32
	for _, e := range stts {
		if i < base+e.SampleCount {
			return e.SampleDelta, nil
		}
		base += e.SampleCount
	}
	return 0, fault.New(fault.CodeCorruptBox, "stts does not cover sample %d", i+1)
}

// samplesPerChunk expands the run-length stsc table into one entry per chunk.
func samplesPerChunk(stsc []mp4.StscEntry, chunkCount uint32) ([]uint32, *fault.Error) {
	if len(stsc) == 0 {
		return nil, fault.New(fault.CodeCorruptBox, "empty stsc table")
	}
	out := make([]uint32, chunkCount)
	for i := range stsc {
		first := stsc[i].FirstChunk
		if first == 0 || first > chunkCount {
			return nil, fault.New(fault.CodeCorruptBox,
				"stsc first_chunk %d out of range [1,%d]", first, chunkCount)
		}
		last := chunkCount
		if i+1 < len(stsc) {
			last = stsc[i+1].FirstChunk - 1
		}
		for c := first; c <= last; c++ {
			out[c-1] = stsc[i].SamplesPerChunk
		}
	}
	for c, n := range out {
		if n == 0 {
			return nil, fault.New(fault.CodeCorruptBox,
				"chunk %d not covered by stsc", c+1)
		}
	}
	return out, nil
}
