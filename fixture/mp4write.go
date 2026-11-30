package fixture

import (
	"bytes"
	"errors"
	"io"

	"github.com/abema/go-mp4"
)

// SampleSpec describes one sample placed in a fragment.
type SampleSpec struct {
	Payload  []byte
	Duration uint32 // native track ticks
	Keyframe bool
}

// EmsgSpec describes one emsg box emitted ahead of a moof.
type EmsgSpec struct {
	Timescale             uint32
	PresentationTimeDelta uint32
	EventDuration         uint32
	ID                    uint32
	Scheme                string
	Value                 string
	Message               []byte
}

func brand(b string) [4]byte {
	var out [4]byte
	copy(out[:], b)
	return out
}

// marshalBox writes one complete box (header via StartBox, payload via
// Marshal, size fix-up via EndBox). Every leaf box must go through this so the
// on-disk box headers are present and consistent.
func marshalBox(w *mp4.Writer, typ mp4.BoxType, box mp4.IImmutableBox) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: typ}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, box, mp4.Context{}); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

// writeStyp emits a segment-type box.
func writeStyp(w *mp4.Writer) error {
	styp := &mp4.Styp{
		MajorBrand:       brand("msdh"),
		MinorVersion:     0,
		CompatibleBrands: []mp4.CompatibleBrandElem{{CompatibleBrand: brand("msdh")}, {CompatibleBrand: brand("iso6")}},
	}
	return marshalBox(w, mp4.BoxTypeStyp(), styp)
}

// writeEmsg emits a version-0 emsg box.
func writeEmsg(w *mp4.Writer, e EmsgSpec) error {
	box := &mp4.Emsg{
		FullBox:               mp4.FullBox{Version: 0},
		SchemeIdUri:           e.Scheme,
		Value:                 e.Value,
		Timescale:             e.Timescale,
		PresentationTimeDelta: e.PresentationTimeDelta,
		EventDuration:         e.EventDuration,
		Id:                    e.ID,
		MessageData:           e.Message,
	}
	return marshalBox(w, mp4.BoxTypeEmsg(), box)
}

// trun flag bits (ISO/IEC 14496-12).
const (
	trunDataOffset    = 0x000001
	trunFirstFlags    = 0x000004
	trunSampleDur     = 0x000100
	trunSampleSize    = 0x000200
	trunSampleFlags   = 0x000400
	sampleFlagNonSync = 0x00010000 // sample_depends_on != 2
)

// WriteFragment serializes one single-track fMP4 media segment:
// styp, optional emsg boxes, moof/traf(tfhd,tfdt,trun), mdat.
// baseDecode is the tfdt value in the track's native time base.
func WriteFragment(trackID uint32, seq uint32, baseDecode uint64, samples []SampleSpec, emsgs []EmsgSpec) ([]byte, error) {
	mem := &memFile{}
	w := mp4.NewWriter(mem)
	if err := writeStyp(w); err != nil {
		return nil, err
	}
	for i := range emsgs {
		if err := writeEmsg(w, emsgs[i]); err != nil {
			return nil, err
		}
	}

	// moof > traf
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMoof()}); err != nil {
		return nil, err
	}
	if err := marshalBox(w, mp4.BoxTypeMfhd(), &mp4.Mfhd{SequenceNumber: seq}); err != nil {
		return nil, err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTraf()}); err != nil {
		return nil, err
	}
	tfhd := &mp4.Tfhd{FullBox: mp4.FullBox{Flags: [3]byte{0x02, 0x00, 0x00}}, TrackID: trackID}
	if err := marshalBox(w, mp4.BoxTypeTfhd(), tfhd); err != nil {
		return nil, err
	}
	tfdt := &mp4.Tfdt{FullBox: mp4.FullBox{Version: 1}, BaseMediaDecodeTimeV1: baseDecode}
	if err := marshalBox(w, mp4.BoxTypeTfdt(), tfdt); err != nil {
		return nil, err
	}
	trunFlags := uint32(trunDataOffset | trunFirstFlags | trunSampleDur | trunSampleSize | trunSampleFlags)
	trun := &mp4.Trun{
		FullBox: mp4.FullBox{Flags: [3]byte{
			byte(trunFlags >> 16),
			byte(trunFlags >> 8),
			byte(trunFlags),
		}},
		SampleCount:      uint32(len(samples)),
		DataOffset:       0, // patched after sizes are known
		FirstSampleFlags: 0,
		Entries:          make([]mp4.TrunEntry, len(samples)),
	}
	for i, s := range samples {
		flags := uint32(0)
		if !s.Keyframe {
			flags = sampleFlagNonSync
		}
		trun.Entries[i] = mp4.TrunEntry{SampleDuration: s.Duration, SampleSize: uint32(len(s.Payload)), SampleFlags: flags}
	}
	if err := marshalBox(w, mp4.BoxTypeTrun(), trun); err != nil {
		return nil, err
	}
	if _, err := w.EndBox(); err != nil { // traf
		return nil, err
	}
	if _, err := w.EndBox(); err != nil { // moof
		return nil, err
	}

	// mdat with concatenated sample payloads
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMdat()}); err != nil {
		return nil, err
	}
	for _, s := range samples {
		if _, err := w.Write(s.Payload); err != nil {
			return nil, err
		}
	}
	if _, err := w.EndBox(); err != nil {
		return nil, err
	}

	// Patch trun.data_offset: byte distance from moof start to first sample
	// (the whole moof box plus the 8-byte mdat header). The moof subtree is
	// copied into its own buffer and parsed from the root with go-mp4, so no
	// synthetic parent box or hand-computed child offset is needed.
	out := mem.buf
	moofOff, moofSize := locateTopLevel(out, "moof")
	if moofOff < 0 {
		return nil, errors.New("moof box not found while patching data_offset")
	}
	moofBytes := out[moofOff : moofOff+int(moofSize)]
	var trunOffset int64 = -1
	handler := func(h *mp4.ReadHandle) (interface{}, error) {
		if h.BoxInfo.Type == mp4.BoxTypeTrun() {
			trunOffset = int64(h.BoxInfo.Offset)
			return nil, nil
		}
		return h.Expand()
	}
	if _, err := mp4.ReadBoxStructure(bytes.NewReader(moofBytes), handler); err != nil {
		return nil, err
	}
	if trunOffset < 0 {
		return nil, errors.New("trun box not found while patching data_offset")
	}
	// trun layout: 8 box header + 4 version/flags + 4 sample_count, then the
	// data_offset field (flag 0x1 is always set in the trun we write).
	fieldAt := int64(moofOff) + trunOffset + 8 + 4 + 4
	if _, err := mem.Seek(fieldAt, io.SeekStart); err != nil {
		return nil, err
	}
	dataOffset := uint32(moofSize + 8)
	var nb [4]byte
	nb[0] = byte(dataOffset >> 24)
	nb[1] = byte(dataOffset >> 16)
	nb[2] = byte(dataOffset >> 8)
	nb[3] = byte(dataOffset)
	if _, err := mem.Write(nb[:]); err != nil {
		return nil, err
	}
	return out, nil
}

// locateTopLevel returns the buffer offset and size of the first top-level box
// of the given type, or (-1, 0) when it is absent.
func locateTopLevel(b []byte, want string) (int, uint64) {
	pos := 0
	for pos+8 <= len(b) {
		size := uint64(b[pos])<<24 | uint64(b[pos+1])<<16 | uint64(b[pos+2])<<8 | uint64(b[pos+3])
		if string(b[pos+4:pos+8]) == want {
			return pos, size
		}
		if size < 8 {
			return -1, 0
		}
		pos += int(size)
	}
	return -1, 0
}

// memFile is a real in-memory io.WriteSeeker backed by one contiguous,
// pre-growable byte slice. Writes overwrite at the current cursor and grow the
// backing array as needed, so go-mp4's seek-back-to-patch-size behavior works
// exactly like a regular file.
type memFile struct {
	buf []byte
	pos int64
}

func (m *memFile) ensure(end int64) {
	if end <= int64(len(m.buf)) {
		return
	}
	grown := make([]byte, end)
	copy(grown, m.buf)
	m.buf = grown
}

func (m *memFile) Write(p []byte) (int, error) {
	end := m.pos + int64(len(p))
	m.ensure(end)
	copy(m.buf[m.pos:end], p)
	m.pos = end
	return len(p), nil
}

func (m *memFile) Seek(offset int64, whence int) (int64, error) {
	var np int64
	switch whence {
	case io.SeekStart:
		np = offset
	case io.SeekCurrent:
		np = m.pos + offset
	case io.SeekEnd:
		np = int64(len(m.buf)) + offset
	}
	if np < 0 {
		return 0, errors.New("negative seek position")
	}
	m.pos = np
	return np, nil
}
