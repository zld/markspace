package container

import (
	"fmt"
	"os"

	"github.com/abema/go-mp4"

	"media-check/internal/codec"
	"media-check/internal/fault"
)

// BuildSpec describes a deterministic single-track MP4 to write.
type BuildSpec struct {
	Codec     codec.Kind
	Timescale uint32
	Width     uint16
	Height    uint16
	NALLength int    // 1..4 for H.264/H.265
	ConfigBox string // "avcC", "hvcC" or "av1C"
	Config    []byte // raw payload of the decoder configuration box
	Samples   [][]byte
	KeySample []bool
	// SampleDelta is the decode duration of every sample in track ticks.
	SampleDelta uint32
}

// Build writes a progressive MP4 (ftyp, mdat, moov) and returns its bytes.
//
// The layout is deliberately fixed so that identical input always produces
// identical bytes: no creation times, no random track ids, no free boxes.
func Build(spec BuildSpec) ([]byte, error) {
	if len(spec.Samples) == 0 {
		return nil, fault.New(fault.CodeContainerBadBox, fault.OffsetUnknown, "no samples")
	}
	if spec.Timescale == 0 || spec.SampleDelta == 0 {
		return nil, fault.New(fault.CodeTrackBadTimescale, fault.OffsetUnknown,
			"timescale and sample delta must be positive")
	}
	if spec.ConfigBox == "" {
		return nil, fault.New(fault.CodeContainerBadBox, fault.OffsetUnknown, "missing config box type")
	}
	sampleEntry, brand, err := entryFor(spec.Codec)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp("", "media-check-build-*.mp4")
	if err != nil {
		return nil, fault.Wrap(fault.CodeContainerUnreadable, fault.OffsetUnknown, err, "temp file")
	}
	name := f.Name()
	defer os.Remove(name)
	defer f.Close()

	w := mp4.NewWriter(f)
	// ftyp
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeFtyp()}); err != nil {
		return nil, err
	}
	ftyp := &mp4.Ftyp{MajorBrand: [4]byte{'i', 's', 'o', 'm'}, MinorVersion: 0x200}
	for _, b := range [][4]byte{{'i', 's', 'o', 'm'}, {'i', 's', 'o', '2'}, brand, {'m', 'p', '4', '1'}} {
		ftyp.AddCompatibleBrand(b)
	}
	if _, err := mp4.Marshal(w, ftyp, mp4.Context{}); err != nil {
		return nil, err
	}
	if _, err := w.EndBox(); err != nil {
		return nil, err
	}

	// mdat: all samples concatenated in order, each sample its own chunk.
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMdat()}); err != nil {
		return nil, err
	}
	offset := uint64(0)
	cur, err := f.Seek(0, 1)
	if err != nil {
		return nil, err
	}
	base := uint64(cur)
	chunkOffsets := make([]uint32, 0, len(spec.Samples))
	sizes := make([]uint32, 0, len(spec.Samples))
	for _, s := range spec.Samples {
		if len(s) == 0 {
			return nil, fault.New(fault.CodeContainerBadBox, int64(base+offset), "empty sample")
		}
		chunkOffsets = append(chunkOffsets, uint32(base+offset))
		sizes = append(sizes, uint32(len(s)))
		if _, err := w.Write(s); err != nil {
			return nil, err
		}
		offset += uint64(len(s))
	}
	if _, err := w.EndBox(); err != nil {
		return nil, err
	}

	// moov
	if err := encodeMoov(w, spec, sampleEntry, chunkOffsets, sizes, uint64(len(spec.Samples))*uint64(spec.SampleDelta)); err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(name)
}

func entryFor(k codec.Kind) (entry string, brand [4]byte, err error) {
	switch k {
	case codec.H264:
		return "avc1", [4]byte{'a', 'v', 'c', '1'}, nil
	case codec.H265:
		return "hvc1", [4]byte{'h', 'v', 'c', '1'}, nil
	case codec.AV1:
		return "av01", [4]byte{'a', 'v', '0', '1'}, nil
	}
	return "", [4]byte{}, fault.New(fault.CodeCodecUnsupported, fault.OffsetUnknown, "%v has no MP4 sample entry", k)
}

func encodeMoov(w *mp4.Writer, spec BuildSpec, sampleEntry string, chunkOffsets, sizes []uint32, duration uint64) error {
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMoov()}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMvhd()}); err != nil {
		return err
	}
	mvhd := &mp4.Mvhd{Timescale: spec.Timescale, DurationV0: uint32(duration), NextTrackID: 2,
		Rate: 0x00010000, Volume: 0x0100,
		Matrix: [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}}
	if _, err := mp4.Marshal(w, mvhd, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTrak()}); err != nil {
		return err
	}
	// tkhd: flags 0x000003 (enabled, in movie)
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTkhd()}); err != nil {
		return err
	}
	tkhd := &mp4.Tkhd{FullBox: mp4.FullBox{Flags: [3]byte{0, 0, 3}},
		TrackID: 1, DurationV0: uint32(duration),
		Matrix: [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000},
		Width:  uint32(spec.Width) << 16, Height: uint32(spec.Height) << 16}
	if _, err := mp4.Marshal(w, tkhd, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMdia()}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMdhd()}); err != nil {
		return err
	}
	mdhd := &mp4.Mdhd{Timescale: spec.Timescale, DurationV0: uint32(duration), Language: [3]byte{'u', 'n', 'd'}}
	if _, err := mp4.Marshal(w, mdhd, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeHdlr()}); err != nil {
		return err
	}
	hdlr := &mp4.Hdlr{HandlerType: [4]byte{'v', 'i', 'd', 'e'}, Name: "VideoHandler"}
	if _, err := mp4.Marshal(w, hdlr, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMinf()}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeVmhd()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Vmhd{FullBox: mp4.FullBox{Flags: [3]byte{0, 0, 1}}}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	// dinf > dref > url
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeDinf()}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeDref()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Dref{EntryCount: 1}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeUrl()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Url{FullBox: mp4.FullBox{Flags: [3]byte{0, 0, 1}}}, mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}

	// stbl
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStbl()}); err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStsd()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Stsd{EntryCount: 1}, mp4.Context{}); err != nil {
		return err
	}
	if err := writeSampleEntry(w, spec, sampleEntry); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	// stts
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStts()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Stts{EntryCount: 1,
		Entries: []mp4.SttsEntry{{SampleCount: uint32(len(sizes)), SampleDelta: spec.SampleDelta}}},
		mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	// stsc: one sample per chunk
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStsc()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Stsc{EntryCount: 1,
		Entries: []mp4.StscEntry{{FirstChunk: 1, SamplesPerChunk: 1, SampleDescriptionIndex: 1}}},
		mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	// stsz
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStsz()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Stsz{SampleCount: uint32(len(sizes)), EntrySize: sizes},
		mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	// stss only when some sample is not a keyframe.
	var sync []uint32
	for i, k := range spec.KeySample {
		if k {
			sync = append(sync, uint32(i+1))
		}
	}
	if len(sync) != len(sizes) {
		if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStss()}); err != nil {
			return err
		}
		if _, err := mp4.Marshal(w, &mp4.Stss{EntryCount: uint32(len(sync)), SampleNumber: sync},
			mp4.Context{}); err != nil {
			return err
		}
		if _, err := w.EndBox(); err != nil {
			return err
		}
	}
	// stco
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeStco()}); err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Stco{EntryCount: uint32(len(chunkOffsets)), ChunkOffset: chunkOffsets},
		mp4.Context{}); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil { // stbl
		return err
	}
	if _, err := w.EndBox(); err != nil { // minf
		return err
	}
	if _, err := w.EndBox(); err != nil { // mdia
		return err
	}
	if _, err := w.EndBox(); err != nil { // trak
		return err
	}
	if _, err := w.EndBox(); err != nil { // moov
		return err
	}
	return nil
}

func writeSampleEntry(w *mp4.Writer, spec BuildSpec, sampleEntry string) error {
	typ, ok := sampleEntryType(sampleEntry)
	if !ok {
		return fault.New(fault.CodeCodecUnsupported, fault.OffsetUnknown, "sample entry %q", sampleEntry)
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: typ}); err != nil {
		return err
	}
	var name [32]byte
	copy(name[1:], "media-check")
	name[0] = byte(len("media-check"))
	se := &mp4.VisualSampleEntry{
		SampleEntry:     mp4.SampleEntry{AnyTypeBox: mp4.AnyTypeBox{Type: typ}, DataReferenceIndex: 1},
		Width:           spec.Width,
		Height:          spec.Height,
		Horizresolution: 0x00480000,
		Vertresolution:  0x00480000,
		FrameCount:      1,
		Compressorname:  name,
		Depth:           0x0018,
		PreDefined3:     -1,
	}
	if _, err := mp4.Marshal(w, se, mp4.Context{}); err != nil {
		return err
	}
	cfgType, err := configBoxType(spec.ConfigBox)
	if err != nil {
		return err
	}
	if _, err := w.StartBox(&mp4.BoxInfo{Type: cfgType}); err != nil {
		return err
	}
	if _, err := w.Write(spec.Config); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}
	_, err = w.EndBox()
	return err
}

func sampleEntryType(name string) (mp4.BoxType, bool) {
	switch name {
	case "avc1":
		return mp4.BoxTypeAvc1(), true
	case "hvc1":
		return mp4.BoxTypeHvc1(), true
	case "av01":
		return mp4.BoxTypeAv01(), true
	}
	return mp4.BoxType{}, false
}

func configBoxType(name string) (mp4.BoxType, error) {
	switch name {
	case "avcC":
		return mp4.BoxTypeAvcC(), nil
	case "hvcC":
		return mp4.BoxTypeHvcC(), nil
	case "av1C":
		return mp4.BoxTypeAv1C(), nil
	}
	return mp4.BoxType{}, fault.New(fault.CodeContainerBadBox, fault.OffsetUnknown,
		"unsupported config box %q", name)
}

// FormatSummary is a human-readable description of a parsed file.
func FormatSummary(f *File) string {
	return fmt.Sprintf("brand=%s timescale=%d tracks=%d moov=%d mdat=%d",
		f.MajorBrand, f.Timescale, len(f.Tracks), f.MoovOffset, f.MdatOffset)
}
