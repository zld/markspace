// Package index builds a verifiable random-access index over a
// validated WAV file. Every block records its half-open sample span and
// the corresponding absolute WAV byte range, so interval reads return
// exact raw bytes with zero sample deviation at either boundary.
package index

import (
	"fmt"

	"mediavault/internal/clock"
	"mediavault/internal/wav"
)

// Stable error codes for index construction and lookup.
const (
	ErrBadBlockSize = "INDEX_BAD_BLOCK_SIZE"
	ErrRangeInvalid = "INDEX_RANGE_INVALID"
)

// Block is one indexed unit of PCM frames.
type Block struct {
	Index       int
	StartSample int64 // inclusive
	EndSample   int64 // exclusive
	ByteOffset  int64 // absolute WAV file offset of StartSample
	Length      int64 // byte length of the block payload
	Frames      int64
}

// Format is the layout snapshot stored alongside the index so that
// fingerprints and archive manifests can verify compatibility.
type Format struct {
	SampleRate    uint32
	Channels      uint16
	BitsPerSample uint16
	FrameSize     int
}

// Index is the full random-access layout of one WAV file.
type Index struct {
	Format       Format
	TotalFrames  int64
	BlockFrames  int64
	Blocks       []Block
	// dataOffset is the WAV payload base used to compute byte ranges.
	dataOffset int64
	frameSize  int64
}

// Build partitions the material into blocks of blockFrames frames.
// The final block may be shorter; no padding is introduced.
func Build(fr *wav.Reader, blockFrames int) (*Index, error) {
	if blockFrames <= 0 {
		return nil, &clock.Error{Code: ErrBadBlockSize, Message: fmt.Sprintf("block size %d must be positive", blockFrames)}
	}
	f := fr.Format
	idx := &Index{
		Format: Format{
			SampleRate:    f.SampleRate,
			Channels:      f.Channels,
			BitsPerSample: f.BitsPerSample,
			FrameSize:     f.FrameSize,
		},
		TotalFrames: f.Frames,
		BlockFrames: int64(blockFrames),
		dataOffset:  f.DataOffset,
		frameSize:   int64(f.FrameSize),
	}
	for start := int64(0); start < f.Frames; start += int64(blockFrames) {
		end := start + int64(blockFrames)
		if end > f.Frames {
			end = f.Frames
		}
		idx.Blocks = append(idx.Blocks, Block{
			Index:       len(idx.Blocks),
			StartSample: start,
			EndSample:   end,
			ByteOffset:  f.DataOffset + start*int64(f.FrameSize),
			Length:      (end - start) * int64(f.FrameSize),
			Frames:      end - start,
		})
	}
	return idx, nil
}

// Span identifies the blocks overlapping the half-open sample range
// [start, end) together with the per-block trimmed sample window.
type Span struct {
	Block       Block
	ReadStart   int64 // inclusive sample relative to the whole material
	ReadEnd     int64 // exclusive sample relative to the whole material
}

// Lookup resolves a half-open sample range to covering blocks.
func (ix *Index) Lookup(start, end int64) ([]Span, error) {
	if start < 0 || end < start || end > ix.TotalFrames {
		return nil, &clock.Error{
			Code:    ErrRangeInvalid,
			Message: fmt.Sprintf("range [%d,%d) outside material [0,%d)", start, end, ix.TotalFrames),
		}
	}
	var spans []Span
	for _, b := range ix.Blocks {
		if b.EndSample <= start || b.StartSample >= end {
			continue
		}
		rs, re := b.StartSample, b.EndSample
		if rs < start {
			rs = start
		}
		if re > end {
			re = end
		}
		spans = append(spans, Span{Block: b, ReadStart: rs, ReadEnd: re})
	}
	return spans, nil
}

// ReadRange returns the exact raw bytes of the half-open sample range
// [start, end). The byte offset is derived from the index and checked
// against the WAV payload layout, so head and tail deviation are zero.
func (ix *Index) ReadRange(fr *wav.Reader, start, end int64) ([]byte, error) {
	spans, err := ix.Lookup(start, end)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, (end-start)*ix.frameSize)
	for _, sp := range spans {
		wantOff := ix.dataOffset + sp.ReadStart*ix.frameSize
		if sp.Block.ByteOffset > wantOff || wantOff >= sp.Block.ByteOffset+sp.Block.Length {
			return nil, &clock.Error{Code: ErrRangeInvalid, Message: "index offset does not cover requested window"}
		}
		b, err := fr.ReadFrames(sp.ReadStart, sp.ReadEnd)
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
	return out, nil
}

// EventWindow maps two exact event times through the shared clock
// mapper and returns the half-open sample window between them.
func (ix *Index) EventWindow(m *clock.Mapper, startT, endT clock.Rational) (startSample, endSample int64, err error) {
	if startSample, _, err = m.MapTime(startT); err != nil {
		return 0, 0, err
	}
	if endSample, _, err = m.MapTime(endT); err != nil {
		return 0, 0, err
	}
	if _, err = ix.Lookup(startSample, endSample); err != nil {
		return 0, 0, err
	}
	return startSample, endSample, nil
}
