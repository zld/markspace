// Package mp4 scans fragmented MP4 media traces. It reads track time bases and
// per-fragment timing/keyframe information without decoding media, and turns
// out-of-range fragments or invalid durations into structured errors that
// name both the track and the offending file offset.
package mp4

import (
	"io"

	gomp4 "github.com/abema/go-mp4"

	"rtrepair/internal/clock"
	merrors "rtrepair/internal/errors"
)

// Track describes one track's time base. All times on the track are exact
// fractions of one timescale unit.
type Track struct {
	ID        uint32
	Handler   string
	Timescale uint32
}

// Fragment is one moof/mdat unit. Times are converted from track units into
// exact seconds; offsets point at the moof box in the original file.
type Fragment struct {
	TrackID    uint32
	Sequence   uint32
	MoofOffset int64
	BaseTime   uint64
	// Start/Duration are exact playback seconds for this fragment.
	Start    clock.Rat
	Duration clock.Rat
	Samples  int
	// KeyframeSamples are 0-based indexes within the fragment carrying sync
	// sample flags (trun 0x000400 / tfhd defaults).
	KeyframeSamples []int
	// PayloadOffset locates the fragment's media bytes inside the mdat box.
	PayloadOffset int64
	PayloadSize   int64
}

// Scan is the usable result of a trace: valid tracks and fragments plus the
// structured problems encountered. Corrupt fragments are absent from
// Fragments but present in Problems, so valid work is never discarded.
type Scan struct {
	Tracks    []Track
	Fragments []Fragment
	Problems  []*merrors.Error
}

// fragmentFlags are the trun/tfhd flag bits this scanner understands.
const (
	trunDataOffset       uint32 = 0x000001
	trunFirstSampleFlags uint32 = 0x000004
	trunSampleDuration   uint32 = 0x000100
	trunSampleSize       uint32 = 0x000200
	trunSampleFlags      uint32 = 0x000400
	sampleNonSync        uint32 = 0x00010000
)

// per-walk state
type walkState struct {
	source       string
	scan         *Scan
	currentTrack *Track
	moofOffset   int64
	seq          uint32
	tfhd         *gomp4.Tfhd
	tfdt         *gomp4.Tfdt
	trun         *gomp4.Trun
}

// ScanTrace parses a seekable fragmented MP4 stream.
func ScanTrace(r io.ReadSeeker, source string) (*Scan, error) {
	st := &walkState{source: source, scan: &Scan{}, moofOffset: -1}
	_, err := gomp4.ReadBoxStructure(r, st.handle)
	if err != nil {
		return st.scan, merrors.Wrap(merrors.StageMP4, merrors.ReasonInvalidBox, source, -1, "mp4 structure parse", err)
	}
	return st.scan, nil
}

func (st *walkState) handle(h *gomp4.ReadHandle) (interface{}, error) {
	t := h.BoxInfo.Type
	off := int64(h.BoxInfo.Offset)
	path := h.Path

	switch {
	case t == gomp4.BoxTypeTkhd():
		st.readTkhd(h, off)
	case t == gomp4.BoxTypeMdhd():
		st.readMdhd(h, off)
	case t == gomp4.BoxTypeHdlr():
		st.readHdlr(h, off)
	case t == gomp4.BoxTypeMoof():
		st.moofOffset = off
		st.tfhd, st.tfdt, st.trun = nil, nil, nil
		// Container boxes are not auto-recursed; expand to walk moof children.
		if _, err := h.Expand(); err != nil {
			st.problem(merrors.ReasonInvalidBox, off, "moof expand")
			return nil, nil
		}
	case t == gomp4.BoxTypeMfhd() && st.insideMoof(path):
		st.readMfhd(h, off)
	case t == gomp4.BoxTypeTfhd() && st.insideMoof(path):
		st.readTfhd(h, off)
	case t == gomp4.BoxTypeTfdt() && st.insideMoof(path):
		st.readTfdt(h, off)
	case t == gomp4.BoxTypeTrun() && st.insideMoof(path):
		st.readTrun(h, off)
	case t == gomp4.BoxTypeMdat() && st.tfhd != nil:
		st.finalizeFragment(h, off)
	case isContainer(t):
		// moov/trak/mdia/minf/stbl/traf must be expanded to reach leaves.
		if _, err := h.Expand(); err != nil {
			st.problem(merrors.ReasonInvalidBox, off, "container expand")
			return nil, nil
		}
	}
	return nil, nil
}

// isContainer reports box types that only hold child boxes.
func isContainer(t gomp4.BoxType) bool {
	switch t {
	case gomp4.BoxTypeMoov(),
		gomp4.BoxTypeTrak(),
		gomp4.BoxTypeMdia(),
		gomp4.BoxTypeMinf(),
		gomp4.BoxTypeStbl(),
		gomp4.BoxTypeTraf():
		return true
	}
	return false
}

func (st *walkState) insideMoof(path gomp4.BoxPath) bool {
	for _, p := range path {
		if p == gomp4.BoxTypeMoof() {
			return true
		}
	}
	return false
}

func (st *walkState) problem(reason merrors.Reason, off int64, msg string) {
	st.scan.Problems = append(st.scan.Problems,
		merrors.New(merrors.StageMP4, reason, st.source, off, msg))
}

func (st *walkState) readTkhd(h *gomp4.ReadHandle, off int64) {
	box, _, err := h.ReadPayload()
	if err != nil {
		st.problem(merrors.ReasonInvalidBox, off, "tkhd payload")
		return
	}
	tkhd, ok := box.(*gomp4.Tkhd)
	if !ok {
		st.problem(merrors.ReasonInvalidBox, off, "tkhd type assertion")
		return
	}
	st.scan.Tracks = append(st.scan.Tracks, Track{ID: tkhd.TrackID})
	st.currentTrack = &st.scan.Tracks[len(st.scan.Tracks)-1]
}

func (st *walkState) readMdhd(h *gomp4.ReadHandle, off int64) {
	box, _, err := h.ReadPayload()
	if err != nil {
		st.problem(merrors.ReasonInvalidBox, off, "mdhd payload")
		return
	}
	mdhd, ok := box.(*gomp4.Mdhd)
	if !ok {
		st.problem(merrors.ReasonInvalidBox, off, "mdhd type assertion")
		return
	}
	if mdhd.Timescale == 0 {
		st.problem(merrors.ReasonInvalidTrack, off, "zero timescale")
		return
	}
	if st.currentTrack != nil {
		st.currentTrack.Timescale = mdhd.Timescale
	}
}

func (st *walkState) readHdlr(h *gomp4.ReadHandle, off int64) {
	box, _, err := h.ReadPayload()
	if err != nil {
		st.problem(merrors.ReasonInvalidBox, off, "hdlr payload")
		return
	}
	hdlr, ok := box.(*gomp4.Hdlr)
	if !ok {
		st.problem(merrors.ReasonInvalidBox, off, "hdlr type assertion")
		return
	}
	if st.currentTrack != nil {
		st.currentTrack.Handler = string(hdlr.HandlerType[:])
	}
}

func (st *walkState) readMfhd(h *gomp4.ReadHandle, off int64) {
	box, _, err := h.ReadPayload()
	if err != nil {
		st.problem(merrors.ReasonInvalidBox, off, "mfhd payload")
		return
	}
	if mfhd, ok := box.(*gomp4.Mfhd); ok {
		st.seq = mfhd.SequenceNumber
	}
}

func (st *walkState) readTfhd(h *gomp4.ReadHandle, off int64) {
	box, _, err := h.ReadPayload()
	if err != nil {
		st.problem(merrors.ReasonInvalidBox, off, "tfhd payload")
		return
	}
	tfhd, ok := box.(*gomp4.Tfhd)
	if !ok {
		st.problem(merrors.ReasonInvalidBox, off, "tfhd type assertion")
		return
	}
	st.tfhd = tfhd
}

func (st *walkState) readTfdt(h *gomp4.ReadHandle, off int64) {
	box, _, err := h.ReadPayload()
	if err != nil {
		st.problem(merrors.ReasonInvalidBox, off, "tfdt payload")
		return
	}
	if tfdt, ok := box.(*gomp4.Tfdt); ok {
		st.tfdt = tfdt
	}
}

func (st *walkState) readTrun(h *gomp4.ReadHandle, off int64) {
	box, _, err := h.ReadPayload()
	if err != nil {
		st.problem(merrors.ReasonInvalidBox, off, "trun payload")
		return
	}
	if trun, ok := box.(*gomp4.Trun); ok {
		st.trun = trun
	}
}
