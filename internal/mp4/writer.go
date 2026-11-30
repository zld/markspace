package mp4

import (
	"io"

	gomp4 "github.com/abema/go-mp4"
)

// SampleSpec describes one media sample for fragment generation.
type SampleSpec struct {
	Duration uint32
	Size     uint32
	Keyframe bool
	Payload  []byte
}

// FragmentSpec describes one generated moof/mdat fragment.
type FragmentSpec struct {
	Sequence uint32
	BaseTime uint64
	Samples  []SampleSpec
}

// TraceSpec parameterizes a generated fragmented MP4 trace.
type TraceSpec struct {
	TrackID   uint32
	Timescale uint32
	Handler   string
	Fragments []FragmentSpec
}

// Fixed on-wire sizes of the boxes emitted by this writer. The *_full
// constants are full-box sizes INCLUDING the 4-byte version/flags field but
// EXCLUDING the 8-byte box header; they match gomp4.Marshal output exactly.
const (
	headerSize       = int64(8) // plain box header (size + type)
	mfhdFullSize     = int64(8) // 4 version/flags + 4 sequence
	tfhdFullSize     = int64(8) // 4 version/flags + 4 track id
	tfdtV1FullSize   = int64(12)
	trunFixedFull    = int64(8) // 4 version/flags + 4 sample count
	trunOptFieldSize = int64(4) // DataOffset and FirstSampleFlags each
	trunEntrySize    = int64(12)
)

// moofSize computes the exact byte size of a fragment's moof box. The trun
// carries DataOffset and FirstSampleFlags plus one 12-byte entry per sample.
func moofSize(sampleCount int) int64 {
	mfhd := headerSize + mfhdFullSize
	tfhd := headerSize + tfhdFullSize
	tfdt := headerSize + tfdtV1FullSize
	trun := headerSize + trunFixedFull + 2*trunOptFieldSize +
		int64(sampleCount)*trunEntrySize
	traf := headerSize + tfhd + tfdt + trun
	return headerSize + mfhd + traf
}

// WriteFragmented writes a deterministic fragmented MP4 stream to w. It is
// shared by tests and the fixture generator; no media is decoded.
func WriteFragmented(w io.WriteSeeker, spec TraceSpec) error {
	mw := gomp4.NewWriter(w)
	if err := writeFtyp(mw); err != nil {
		return err
	}
	if err := writeMoov(mw, spec); err != nil {
		return err
	}
	for _, f := range spec.Fragments {
		if err := writeFragment(mw, spec, f); err != nil {
			return err
		}
	}
	return nil
}

func boxInfo(typ gomp4.BoxType) *gomp4.BoxInfo {
	return &gomp4.BoxInfo{Type: typ}
}

func marshalInto(mw *gomp4.Writer, box gomp4.IImmutableBox) error {
	_, err := gomp4.Marshal(mw, box, gomp4.Context{})
	return err
}

// writeBox emits a complete leaf box: 8-byte header followed by its payload.
// gomp4.Marshal writes only the payload, so the box header is explicit.
func writeBox(mw *gomp4.Writer, box gomp4.IImmutableBox) error {
	if _, err := mw.StartBox(&gomp4.BoxInfo{Type: box.GetType()}); err != nil {
		return err
	}
	if err := marshalInto(mw, box); err != nil {
		return err
	}
	_, err := mw.EndBox()
	return err
}

func writeFtyp(mw *gomp4.Writer) error {
	if _, err := mw.StartBox(boxInfo(gomp4.BoxTypeFtyp())); err != nil {
		return err
	}
	if err := marshalInto(mw, &gomp4.Ftyp{
		MajorBrand:   [4]byte{'i', 's', 'o', 'm'},
		MinorVersion: 512,
		CompatibleBrands: []gomp4.CompatibleBrandElem{
			{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}},
			{CompatibleBrand: [4]byte{'i', 's', 'o', '2'}},
		},
	}); err != nil {
		return err
	}
	_, err := mw.EndBox()
	return err
}

func writeMoov(mw *gomp4.Writer, spec TraceSpec) error {
	if _, err := mw.StartBox(boxInfo(gomp4.BoxTypeMoov())); err != nil {
		return err
	}
	if err := writeBox(mw, &gomp4.Mvhd{Timescale: spec.Timescale}); err != nil {
		return err
	}
	if _, err := mw.StartBox(boxInfo(gomp4.BoxTypeTrak())); err != nil {
		return err
	}
	if err := writeBox(mw, &gomp4.Tkhd{TrackID: spec.TrackID}); err != nil {
		return err
	}
	if _, err := mw.StartBox(boxInfo(gomp4.BoxTypeMdia())); err != nil {
		return err
	}
	if err := writeBox(mw, &gomp4.Mdhd{Timescale: spec.Timescale}); err != nil {
		return err
	}
	if err := writeBox(mw, &gomp4.Hdlr{HandlerType: handlerType(spec.Handler)}); err != nil {
		return err
	}
	if _, err := mw.StartBox(boxInfo(gomp4.BoxTypeMinf())); err != nil {
		return err
	}
	if _, err := mw.StartBox(boxInfo(gomp4.BoxTypeStbl())); err != nil {
		return err
	}
	// Empty sample tables: a fragmented track keeps all timing in moof boxes.
	for _, b := range []gomp4.IImmutableBox{&gomp4.Stts{}, &gomp4.Stsc{}, &gomp4.Stsz{}, &gomp4.Stco{}} {
		if err := writeBox(mw, b); err != nil {
			return err
		}
	}
	// Close stbl, minf, mdia, trak (4 open containers), then moov below.
	if err := endAll(mw, 4); err != nil {
		return err
	}
	_, err := mw.EndBox() // moov
	return err
}

func writeFragment(mw *gomp4.Writer, spec TraceSpec, f FragmentSpec) error {
	moofStart, err := mw.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	moofLen := moofSize(len(f.Samples))
	// Media begins at the first byte after the mdat 8-byte header.
	dataOffset := int32(moofLen + headerSize)

	if _, err := mw.StartBox(boxInfo(gomp4.BoxTypeMoof())); err != nil {
		return err
	}
	if err := writeBox(mw, &gomp4.Mfhd{SequenceNumber: f.Sequence}); err != nil {
		return err
	}
	if _, err := mw.StartBox(boxInfo(gomp4.BoxTypeTraf())); err != nil {
		return err
	}
	tfhd := &gomp4.Tfhd{TrackID: spec.TrackID}
	tfhd.SetFlags(gomp4.TfhdDefaultBaseIsMoof)
	if err := writeBox(mw, tfhd); err != nil {
		return err
	}
	if err := writeBox(mw, &gomp4.Tfdt{
		FullBox:               gomp4.FullBox{Version: 1},
		BaseMediaDecodeTimeV1: f.BaseTime,
	}); err != nil {
		return err
	}
	if err := writeBox(mw, buildTrun(f, dataOffset)); err != nil {
		return err
	}
	if _, err := mw.EndBox(); err != nil { // traf
		return err
	}
	moofInfo, err := mw.EndBox()
	if err != nil {
		return err
	}
	if int64(moofInfo.Size) != moofLen {
		return &sizeMismatch{want: moofLen, got: int64(moofInfo.Size)}
	}

	if _, err := mw.StartBox(boxInfo(gomp4.BoxTypeMdat())); err != nil {
		return err
	}
	for _, s := range f.Samples {
		if _, err := mw.Write(s.Payload); err != nil {
			return err
		}
	}
	if _, err := mw.EndBox(); err != nil {
		return err
	}
	_ = moofStart
	return nil
}

func buildTrun(f FragmentSpec, dataOffset int32) *gomp4.Trun {
	trun := &gomp4.Trun{
		SampleCount:      uint32(len(f.Samples)),
		DataOffset:       dataOffset,
		FirstSampleFlags: 0,
	}
	trun.SetFlags(trunDataOffset | trunFirstSampleFlags | trunSampleDuration | trunSampleSize | trunSampleFlags)
	for i, s := range f.Samples {
		flags := uint32(0)
		if !s.Keyframe {
			flags = sampleNonSync
		}
		if i == 0 {
			trun.FirstSampleFlags = flags
		}
		trun.Entries = append(trun.Entries, gomp4.TrunEntry{
			SampleDuration: s.Duration,
			SampleSize:     s.Size,
			SampleFlags:    flags,
		})
	}
	return trun
}

func endAll(mw *gomp4.Writer, n int) error {
	for i := 0; i < n; i++ {
		if _, err := mw.EndBox(); err != nil {
			return err
		}
	}
	return nil
}

func handlerType(h string) [4]byte {
	var out [4]byte
	copy(out[:], h)
	return out
}

type sizeMismatch struct{ want, got int64 }

func (e *sizeMismatch) Error() string {
	return "mp4: predicted moof size mismatch"
}
