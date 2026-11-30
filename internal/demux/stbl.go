package demux

import (
	"encoding/binary"

	"github.com/abema/go-mp4"

	"mediarc/internal/media"
)

// parseCodec captures the stsd sample entry opaquely. The codec configuration
// is preserved byte-for-byte; the remuxer fails rather than guess if it cannot
// reproduce these bytes.
func parseCodec(sc *boxScanner, stbl *rawBox, tr *Track) error {
	stsd := findFirst(stbl.Children, "stsd")
	if stsd == nil {
		return media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tr.TrackID, stbl.Offset,
			"stbl missing stsd")
	}
	payload, err := sc.readAt(stsd.payloadOffset(), stsd.Size-stsd.HeaderSize)
	if err != nil {
		return err
	}
	if len(payload) < 8 {
		return media.NewErrorAt(media.StageParse, media.CodeTruncatedBox, tr.TrackID, stsd.Offset,
			"stsd payload too short")
	}
	entryCount := binary.BigEndian.Uint32(payload[4:8])
	if entryCount == 0 {
		return media.NewErrorAt(media.StageParse, media.CodeUnsupportedTrack, tr.TrackID, stsd.Offset,
			"stsd has no sample entry")
	}
	if entryCount > 1 {
		// One sample description per track keeps the mapping stable; multi-entry
		// sample tables are outside the supported scope.
		return media.NewErrorAt(media.StageParse, media.CodeUnsupportedTrack, tr.TrackID, stsd.Offset,
			"multiple sample descriptions are not supported")
	}
	// First sample entry begins at payload+8; read its header to get the 4cc.
	if len(payload) < 8+8 {
		return media.NewErrorAt(media.StageParse, media.CodeTruncatedBox, tr.TrackID, stsd.Offset,
			"sample entry header truncated")
	}
	entryStart := stsd.payloadOffset() + 8
	entrySize := int64(binary.BigEndian.Uint32(payload[8:12]))
	if entrySize <= 8 || entryStart+entrySize > stsd.Offset+stsd.Size {
		return media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tr.TrackID, entryStart,
			"invalid sample entry size")
	}
	tr.CodecType = string(payload[12:16])
	raw, err := sc.readAt(entryStart, entrySize)
	if err != nil {
		return err
	}
	tr.CodecConfig = append([]byte(nil), raw...)
	return nil
}

// parseEdits normalizes the edit list into half-open media intervals.
func parseEdits(sc *boxScanner, trak rawBox, tr *Track) error {
	elst := findPath(trak.Children, "edts", "elst")
	if elst == nil {
		return nil
	}
	var el mp4.Elst
	if err := unmarshalBox(sc, *elst, &el); err != nil {
		return media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tr.TrackID, elst.Offset,
			err.Error())
	}
	var movieCursor int64
	for i, e := range el.Entries {
		var segDur, mediaTime int64
		if el.Version == 1 {
			segDur, mediaTime = int64(e.SegmentDurationV1), e.MediaTimeV1
		} else {
			segDur, mediaTime = int64(e.SegmentDurationV0), int64(e.MediaTimeV0)
		}
		ep := EditPoint{MovieStart: movieCursor, MovieEnd: movieCursor + segDur}
		if mediaTime == -1 {
			ep.Empty = true
			ep.MediaStart, ep.MediaEnd = -1, -1
		} else {
			ep.MediaStart = mediaTime
			ep.MediaEnd = mediaTime + segDur
		}
		tr.Edits = append(tr.Edits, ep)
		// A boundary between two non-empty edits is a transition. Fixed
		// half-open ownership: a sample at exactly Boundary is incoming.
		if i > 0 && !ep.Empty {
			tr.Transitions = append(tr.Transitions, Transition{
				TrackID: tr.TrackID, Boundary: ep.MediaStart, Incoming: true,
			})
		}
		movieCursor += segDur
	}
	return nil
}

// parseSamples reconstructs every sample with its exact mdat byte range.
func parseSamples(sc *boxScanner, stbl *rawBox, tr *Track, tid uint32, mdat *rawBox) error {
	if mdat == nil {
		return media.NewErrorAt(media.StageParse, media.CodeBadOffset, tid, stbl.Offset,
			"sample table present but container has no mdat")
	}
	sizes, err := readSizes(sc, stbl, tid)
	if err != nil {
		return err
	}
	chunks, perChunk, err := readChunkLayout(sc, stbl, tid, len(sizes))
	if err != nil {
		return err
	}
	dts, durations, err := readTiming(sc, stbl, tid, len(sizes))
	if err != nil {
		return err
	}
	compositions, err := readComposition(sc, stbl, tid, len(sizes))
	if err != nil {
		return err
	}
	syncs, err := readSync(sc, stbl, tid, len(sizes))
	if err != nil {
		return err
	}
	if len(sizes) > media.MaxSamplesPerTrack {
		return media.NewErrorAt(media.StageParse, media.CodeLimitExceeded, tid, stbl.Offset,
			"sample count exceeds limit")
	}

	tr.Samples = make([]Sample, 0, len(sizes))
	idx := 0
	mdatStart := mdat.Offset // chunk offset may legally point at the mdat header
	mdatEnd := mdat.Offset + mdat.Size
	for chunkIdx, chunkOff := range chunks {
		cursor := int64(chunkOff)
		for j := 0; j < perChunk[chunkIdx]; j++ {
			if idx >= len(sizes) {
				return media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stbl.Offset,
					"stsc/stco declare more samples than stsz")
			}
			n := int64(sizes[idx])
			if n > media.MaxSampleBytes {
				return media.NewErrorAt(media.StageParse, media.CodeLimitExceeded, tid, cursor,
					"sample exceeds maximum sample size")
			}
			end := cursor + n
			// Every sample must lie inside the mdat box (header included).
			if cursor < mdatStart || end > mdatEnd {
				return media.NewErrorAt(media.StageParse, media.CodeBadOffset, tid, cursor,
					"sample byte range outside mdat")
			}
			payload, err := sc.readAt(cursor, n)
			if err != nil {
				return err
			}
			tr.Samples = append(tr.Samples, Sample{
				Index:       uint32(idx),
				Duration:    durations[idx],
				Composition: compositions[idx],
				Sync:        syncs[idx],
				Payload:     append([]byte(nil), payload...),
				SrcRange:    media.ByteRange{Start: cursor, End: end},
			})
			cursor = end
			idx++
		}
	}
	if idx != len(sizes) {
		return media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stbl.Offset,
			"chunk layout covers fewer samples than stsz declares")
	}
	// Validate DTS is strictly non-decreasing and fits int64.
	var prev int64
	for i := range tr.Samples {
		if i > 0 && dts[i] < prev {
			return media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stbl.Offset,
				"sample DTS out of order")
		}
		prev = dts[i]
	}
	return nil
}

func readSizes(sc *boxScanner, stbl *rawBox, tid uint32) ([]uint32, error) {
	stsz := findFirst(stbl.Children, "stsz")
	if stsz == nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stbl.Offset,
			"stbl missing stsz")
	}
	var s mp4.Stsz
	if err := unmarshalBox(sc, *stsz, &s); err != nil {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stsz.Offset, err.Error())
	}
	if s.SampleSize != 0 {
		// Uniform sample size: expand into per-sample sizes.
		if s.SampleSize > media.MaxSampleBytes {
			return nil, media.NewErrorAt(media.StageParse, media.CodeLimitExceeded, tid, stsz.Offset,
				"uniform sample size exceeds maximum")
		}
		out := make([]uint32, s.SampleCount)
		for i := range out {
			out[i] = s.SampleSize
		}
		return out, nil
	}
	if uint32(len(s.EntrySize)) != s.SampleCount {
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, tid, stsz.Offset,
			"stsz entry size/count mismatch")
	}
	return append([]uint32(nil), s.EntrySize...), nil
}
