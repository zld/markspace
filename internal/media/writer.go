package media

import (
	"bytes"
	"encoding/binary"
	"io"

	mp4 "github.com/abema/go-mp4"
)

// writeSeeker is an in-memory io.WriteSeeker used to assemble fMP4 boxes
// (bytes.Buffer lacks Seek).
type writeSeeker struct {
	b   []byte
	pos int64
}

func (w *writeSeeker) Write(p []byte) (int, error) {
	end := int(w.pos) + len(p)
	if end > len(w.b) {
		w.b = append(w.b, make([]byte, end-len(w.b))...)
	}
	copy(w.b[w.pos:end], p)
	w.pos = int64(end)
	return len(p), nil
}

func (w *writeSeeker) Seek(offset int64, whence int) (int64, error) {
	var n int64
	switch whence {
	case io.SeekStart:
		n = offset
	case io.SeekCurrent:
		n = w.pos + offset
	case io.SeekEnd:
		n = int64(len(w.b)) + offset
	}
	if n < 0 {
		return 0, io.ErrUnexpectedEOF
	}
	w.pos = n
	return n, nil
}

// FragmentSpec describes one fMP4 movie fragment (one moof+mdat pair).
type FragmentSpec struct {
	SequenceNumber uint32
	BaseDecodeTime uint64
	Timescale      uint32
	SampleDuration uint32 // timescale units, identical for every sample
	SampleSizes    []uint32
}

// WriteFMp4Segment assembles a valid fMP4 media segment: styp followed by
// one moof (mfhd/traf[tfhd,tfdt,trun]) and mdat carrying deterministic
// payload bytes whose length matches the trun sample sizes.
func WriteFMp4Segment(spec FragmentSpec) ([]byte, error) {
	ws := &writeSeeker{}
	w := mp4.NewWriter(ws)

	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStyp()}); err != nil {
		return nil, err
	}
	if _, err := mp4.Marshal(w, &mp4.Styp{
		MajorBrand:       [4]byte{'i', 's', 'o', 'm'},
		CompatibleBrands: []mp4.CompatibleBrandElem{{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}}},
	}, mp4.Context{}); err != nil {
		return nil, err
	}
	if _, err := w.EndBox(); err != nil {
		return nil, err
	}

	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMoof()}); err != nil {
		return nil, err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMfhd()}); err != nil {
		return nil, err
	}
	if _, err := mp4.Marshal(w, &mp4.Mfhd{SequenceNumber: spec.SequenceNumber}, mp4.Context{}); err != nil {
		return nil, err
	}
	if _, err := w.EndBox(); err != nil {
		return nil, err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTraf()}); err != nil {
		return nil, err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTfhd()}); err != nil {
		return nil, err
	}
	tfhd := &mp4.Tfhd{TrackID: 1, DefaultSampleDuration: spec.SampleDuration}
	tfhd.SetFlags(mp4.TfhdDefaultSampleDurationPresent)
	if _, err := mp4.Marshal(w, tfhd, mp4.Context{}); err != nil {
		return nil, err
	}
	if _, err := w.EndBox(); err != nil {
		return nil, err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTfdt()}); err != nil {
		return nil, err
	}
	tfdt := &mp4.Tfdt{BaseMediaDecodeTimeV1: spec.BaseDecodeTime}
	tfdt.SetVersion(1)
	if _, err := mp4.Marshal(w, tfdt, mp4.Context{}); err != nil {
		return nil, err
	}
	if _, err := w.EndBox(); err != nil {
		return nil, err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTrun()}); err != nil {
		return nil, err
	}
	entries := make([]mp4.TrunEntry, len(spec.SampleSizes))
	for i, size := range spec.SampleSizes {
		entries[i] = mp4.TrunEntry{SampleDuration: spec.SampleDuration, SampleSize: size}
	}
	trun := &mp4.Trun{SampleCount: uint32(len(entries)), Entries: entries}
	// data-offset present + sample-duration + sample-size flags.
	trun.SetFlags(0x000001 | 0x000100 | 0x000200)
	if _, err := mp4.Marshal(w, trun, mp4.Context{}); err != nil {
		return nil, err
	}
	if _, err := w.EndBox(); err != nil { // trun
		return nil, err
	}
	if _, err := w.EndBox(); err != nil { // traf
		return nil, err
	}
	if _, err := w.EndBox(); err != nil { // moof
		return nil, err
	}

	payload := buildPayload(spec)
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMdat()}); err != nil {
		return nil, err
	}
	if _, err := w.Write(payload); err != nil {
		return nil, err
	}
	if _, err := w.EndBox(); err != nil {
		return nil, err
	}
	return ws.b, nil
}

// buildPayload produces deterministic sample content: each sample is a
// run of bytes derived from its ordinal, with total length equal to the
// declared sample sizes. Identical specs always yield identical bytes,
// which is what makes content digests reproducible.
func buildPayload(spec FragmentSpec) []byte {
	var total uint32
	for _, s := range spec.SampleSizes {
		total += s
	}
	out := make([]byte, 0, total)
	for i, size := range spec.SampleSizes {
		chunk := make([]byte, size)
		fill := byte(i%251 + 1)
		for j := range chunk {
			chunk[j] = fill + byte(j%7)
		}
		out = append(out, chunk...)
	}
	return out
}

// TruncateBox mutates a generated segment by cutting tailBytes off the
// end, simulating a write interruption (the last mdat box stays declared
// but its payload is incomplete).
func TruncateBox(segment []byte, tailBytes int) []byte {
	if tailBytes >= len(segment) {
		return segment[:8]
	}
	return segment[:len(segment)-tailBytes]
}

// CorruptBoxSize overwrites the first top-level box size field with an
// oversized value to trigger a box-boundary failure.
func CorruptBoxSize(segment []byte) []byte {
	out := bytes.Clone(segment)
	binary.BigEndian.PutUint32(out[:4], uint32(len(out))*4)
	return out
}
