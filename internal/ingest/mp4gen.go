package ingest

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"

	mp4 "github.com/abema/go-mp4"
)

// NCLX is a primary color description.
type NCLX struct {
	Primaries uint16
	Transfer  uint16
	Matrix    uint16
}

// MP4TrackSpec describes one track of a generated MP4 sample.
type MP4TrackSpec struct {
	Kind       string
	TrackID    uint32
	Timescale  uint32
	Width      uint32
	Height     uint32
	Rotation   int32
	Crop       *Crop
	Color      *NCLX
	ColorAlt   string // secondary color source; conflicts are preserved
	Layout     string
	SampleRate uint32
	Timing     []SampleTiming
}

// WriteMP4 generates a self-contained MP4 sample at path.
func WriteMP4(path string, tracks []MP4TrackSpec) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".mp4gen-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	w := mp4.NewWriter(tmp)
	if err := addLeaf(w, &mp4.Ftyp{MajorBrand: [4]byte{'i', 's', 'o', 'm'},
		CompatibleBrands: []mp4.CompatibleBrandElem{{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}}}}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("moov")}); err != nil {
		return err
	}
	for _, tr := range tracks {
		if err := writeMP4Track(w, tr); err != nil {
			return err
		}
	}
	if _, err := w.EndBox(); err != nil { // moov
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("mdat")}); err != nil {
		return err
	}
	if _, err := w.Write([]byte{0, 0, 0, 0}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil { // mdat
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func writeMP4Track(w *mp4.Writer, tr MP4TrackSpec) error {
	var dur uint64
	for _, r := range tr.Timing {
		dur += uint64(r.Delta) * uint64(r.Count)
	}
	start := func(typ string) error {
		_, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType(typ)})
		return err
	}
	end := func() error { _, err := w.EndBox(); return err }

	if err := start("trak"); err != nil {
		return err
	}
	volume := int16(0)
	if tr.Kind == KindAudio {
		volume = 0x0100
	}
	if err := addLeaf(w, &mp4.Tkhd{
		FullBox: mp4.FullBox{Version: 0, Flags: [3]byte{0, 0, 7}},
		TrackID: tr.TrackID, DurationV0: uint32(dur),
		Volume: volume, Matrix: rotationMatrix(tr.Rotation),
		Width: tr.Width << 16, Height: tr.Height << 16,
	}); err != nil {
		return err
	}
	for _, s := range []string{"mdia"} {
		if err := start(s); err != nil {
			return err
		}
	}
	if err := addLeaf(w, &mp4.Mdhd{Timescale: tr.Timescale, DurationV0: uint32(dur),
		Language: [3]byte{'u', 'n', 'd'}}); err != nil {
		return err
	}
	handler := [4]byte{'v', 'i', 'd', 'e'}
	if tr.Kind == KindAudio {
		handler = [4]byte{'s', 'o', 'u', 'n'}
	}
	if err := addLeaf(w, &mp4.Hdlr{HandlerType: handler, Name: "mediapack"}); err != nil {
		return err
	}
	if err := start("minf"); err != nil {
		return err
	}
	if tr.Kind == KindAudio {
		if err := addLeaf(w, &mp4.Smhd{}); err != nil {
			return err
		}
	} else {
		if err := addLeaf(w, &mp4.Vmhd{FullBox: mp4.FullBox{Flags: [3]byte{0, 0, 1}}}); err != nil {
			return err
		}
	}
	if err := start("stbl"); err != nil {
		return err
	}
	if err := writeStsd(w, tr); err != nil {
		return err
	}
	entries := make([]mp4.SttsEntry, len(tr.Timing))
	for i, r := range tr.Timing {
		entries[i] = mp4.SttsEntry{SampleCount: r.Count, SampleDelta: r.Delta}
	}
	if err := addLeaf(w, &mp4.Stts{EntryCount: uint32(len(entries)), Entries: entries}); err != nil {
		return err
	}
	for _, s := range []string{"stbl", "minf", "mdia", "trak"} {
		if err := end(); err != nil {
			return err
		}
		_ = s
	}
	return nil
}

// writeStsd writes the sample description box with a hand-encoded sample
// entry followed by the project-defined child boxes.
func writeStsd(w *mp4.Writer, tr MP4TrackSpec) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("stsd")}); err != nil {
		return err
	}
	var hdr [8]byte // version/flags + entry count
	binary.BigEndian.PutUint32(hdr[4:], 1)
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if tr.Kind == KindAudio {
		if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("mp4a")}); err != nil {
			return err
		}
		var e [28]byte
		binary.BigEndian.PutUint16(e[6:], 1) // data reference index
		binary.BigEndian.PutUint16(e[16:], 2)
		binary.BigEndian.PutUint16(e[18:], 16)
		binary.BigEndian.PutUint32(e[24:], tr.SampleRate<<16)
		if _, err := w.Write(e[:]); err != nil {
			return err
		}
		if tr.Layout != "" {
			if err := addLeaf(w, &LaytBox{Layout: fixedString(tr.Layout)}); err != nil {
				return err
			}
		}
	} else {
		if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("avc1")}); err != nil {
			return err
		}
		var e [78]byte
		binary.BigEndian.PutUint16(e[6:], 1)
		binary.BigEndian.PutUint16(e[24:], uint16(tr.Width))
		binary.BigEndian.PutUint16(e[26:], uint16(tr.Height))
		binary.BigEndian.PutUint32(e[28:], 0x00480000)
		binary.BigEndian.PutUint32(e[32:], 0x00480000)
		binary.BigEndian.PutUint16(e[36:], 1)
		binary.BigEndian.PutUint16(e[74:], 0x18)
		if _, err := w.Write(e[:]); err != nil {
			return err
		}
		if tr.Color != nil {
			if err := addLeaf(w, &mp4.Colr{
				ColourType: [4]byte{'n', 'c', 'l', 'x'}, ColourPrimaries: tr.Color.Primaries,
				TransferCharacteristics: tr.Color.Transfer, MatrixCoefficients: tr.Color.Matrix,
			}); err != nil {
				return err
			}
		}
		if tr.Crop != nil {
			if err := addLeaf(w, &CropBox{Top: tr.Crop.Top, Left: tr.Crop.Left,
				Bottom: tr.Crop.Bottom, Right: tr.Crop.Right}); err != nil {
				return err
			}
		}
		if tr.ColorAlt != "" {
			if err := addLeaf(w, &ColxBox{Color: fixedString(tr.ColorAlt)}); err != nil {
				return err
			}
		}
	}
	if _, err := w.EndBox(); err != nil { // sample entry
		return err
	}
	_, err := w.EndBox() // stsd
	return err
}

func addLeaf(w *mp4.Writer, box mp4.IImmutableBox) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: box.GetType()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, box, mp4.Context{}); err != nil {
		return err
	}
	_, err := w.EndBox()
	return err
}

// rotationMatrix returns the tkhd display matrix for deg clockwise.
func rotationMatrix(deg int32) [9]int32 {
	const one = 0x10000
	switch ((deg % 360) + 360) % 360 {
	case 90:
		return [9]int32{0, one, 0, -one, 0, 0, 0, 0, 0x40000000}
	case 180:
		return [9]int32{-one, 0, 0, 0, -one, 0, 0, 0, 0x40000000}
	case 270:
		return [9]int32{0, -one, 0, one, 0, 0, 0, 0, 0x40000000}
	default:
		return [9]int32{one, 0, 0, 0, one, 0, 0, 0, 0x40000000}
	}
}

var _ = bytes.MinRead
