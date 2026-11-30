package mp4

import (
	gomp4 "github.com/abema/go-mp4"

	"rtrepair/internal/clock"
	merrors "rtrepair/internal/errors"
)

// finalizeFragment converts the accumulated moof boxes plus the mdat box
// into a validated Fragment. Invalid fragments produce structured problems
// and are skipped, never index entries.
func (st *walkState) finalizeFragment(h *gomp4.ReadHandle, mdatOffset int64) {
	defer func() {
		st.tfhd, st.tfdt, st.trun = nil, nil, nil
		st.moofOffset = -1
	}()

	if st.tfhd == nil {
		st.problem(merrors.ReasonInvalidTrack, mdatOffset, "mdat without tfhd")
		return
	}
	trackID := st.tfhd.TrackID
	track := st.findTrack(trackID)
	if track == nil || track.Timescale == 0 {
		st.problem(merrors.ReasonInvalidTrack, st.moofOffset, "fragment references unknown track")
		return
	}

	trun := st.trun
	if trun == nil {
		st.problem(merrors.ReasonInvalidSample, st.moofOffset, "moof missing trun")
		return
	}
	n := int(trun.SampleCount)
	if n == 0 || n != len(trun.Entries) {
		st.problem(merrors.ReasonInvalidSample, st.moofOffset, "trun sample count mismatch")
		return
	}

	// Sum exact sample durations; reject zero/negative (durations are uint,
	// so zero is the only non-positive case) and overrun of mdat.
	var durationTicks uint64
	var payloadSize int64
	trunFlags := trun.GetFlags()
	for i, e := range trun.Entries {
		dur := e.SampleDuration
		if trunFlags&trunSampleDuration == 0 {
			dur = st.tfhd.DefaultSampleDuration
		}
		if dur == 0 {
			st.problem(merrors.ReasonInvalidSample, st.moofOffset, "zero sample duration")
			return
		}
		durationTicks += uint64(dur)

		size := e.SampleSize
		if trunFlags&trunSampleSize == 0 {
			size = st.tfhd.DefaultSampleSize
		}
		if size == 0 {
			st.problem(merrors.ReasonInvalidSample, st.moofOffset, "zero sample size")
			return
		}
		payloadSize += int64(size)
		_ = i
	}

	// Locate the payload and verify it stays inside the mdat box.
	dataOffset, ok := st.dataOffset(trun, mdatOffset, h.BoxInfo.Size, h.BoxInfo.HeaderSize)
	if !ok {
		st.problem(merrors.ReasonOutOfRange, st.moofOffset, "trun data offset outside mdat")
		return
	}
	mdatPayloadEnd := mdatOffset + int64(h.BoxInfo.Size)
	if dataOffset < 0 || dataOffset+payloadSize > mdatPayloadEnd {
		st.problem(merrors.ReasonOutOfRange, st.moofOffset, "fragment payload exceeds mdat bounds")
		return
	}

	baseTime := uint64(0)
	if st.tfdt != nil {
		baseTime = st.tfdt.GetBaseMediaDecodeTime()
	}
	rate := int64(track.Timescale)
	frag := Fragment{
		TrackID:         trackID,
		Sequence:        st.seq,
		MoofOffset:      st.moofOffset,
		BaseTime:        baseTime,
		Start:           clock.New(int64(baseTime), rate),
		Duration:        clock.New(int64(durationTicks), rate),
		Samples:         n,
		PayloadOffset:   dataOffset,
		PayloadSize:     payloadSize,
		KeyframeSamples: st.keyframes(trun),
	}
	st.scan.Fragments = append(st.scan.Fragments, frag)
}

// dataOffset resolves the absolute byte offset of the first sample.
func (st *walkState) dataOffset(trun *gomp4.Trun, mdatOffset int64, mdatSize, mdatHeader uint64) (int64, bool) {
	if trun.GetFlags()&trunDataOffset == 0 {
		// Default: media starts immediately after the mdat header.
		return mdatOffset + int64(mdatHeader), true
	}
	// trun DataOffset is relative to the start of the owning moof box.
	rel := int64(trun.DataOffset)
	abs := st.moofOffset + rel
	if abs < mdatOffset || uint64(abs) >= uint64(mdatOffset)+mdatSize {
		return 0, false
	}
	return abs, true
}

// keyframes returns 0-based sample indexes whose flags mark a sync sample.
func (st *walkState) keyframes(trun *gomp4.Trun) []int {
	var out []int
	flags := trun.GetFlags()
	for i, e := range trun.Entries {
		sf := st.tfhd.DefaultSampleFlags
		if flags&trunFirstSampleFlags != 0 && i == 0 {
			sf = trun.FirstSampleFlags
		}
		if flags&trunSampleFlags != 0 {
			sf = e.SampleFlags
		}
		if sf&sampleNonSync == 0 {
			out = append(out, i)
		}
	}
	return out
}

func (st *walkState) findTrack(id uint32) *Track {
	for i := range st.scan.Tracks {
		if st.scan.Tracks[i].ID == id {
			return &st.scan.Tracks[i]
		}
	}
	return nil
}
