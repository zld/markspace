package fixture

import (
	"encoding/binary"
	"os"

	gomp4 "github.com/abema/go-mp4"
)

// writeMP4 writes a minimal but valid MP4 with one video track whose samples
// are the given frame payloads, returning each sample's file offset.
func writeMP4(path string, frames [][]byte) ([]int64, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	w := gomp4.NewWriter(f)

	add := func(bi *gomp4.BoxInfo, box gomp4.IImmutableBox) error {
		if _, err := w.StartBox(bi); err != nil {
			return err
		}
		if _, err := gomp4.Marshal(w, box, gomp4.Context{}); err != nil {
			return err
		}
		_, err := w.EndBox()
		return err
	}
	start := func(t gomp4.BoxType) error {
		_, err := w.StartBox(&gomp4.BoxInfo{Type: t})
		return err
	}
	end := func() error {
		_, err := w.EndBox()
		return err
	}

	matrix := [9]int32{0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000}
	n := uint32(len(frames))
	var sizes []uint32
	for _, fr := range frames {
		sizes = append(sizes, uint32(len(fr)))
	}

	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeFtyp()}, &gomp4.Ftyp{
		MajorBrand:   [4]byte{'i', 's', 'o', 'm'},
		MinorVersion: 0,
		CompatibleBrands: []gomp4.CompatibleBrandElem{
			{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}},
		},
	}); err != nil {
		return nil, err
	}

	if err := start(gomp4.BoxTypeMoov()); err != nil {
		return nil, err
	}
	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeMvhd()}, &gomp4.Mvhd{
		Timescale: 1000, DurationV0: n * TicksPerFrm / (Timescale / 1000),
		Rate: 0x10000, Volume: 0x0100, Matrix: matrix, NextTrackID: TrackID + 1,
	}); err != nil {
		return nil, err
	}
	if err := start(gomp4.BoxTypeTrak()); err != nil {
		return nil, err
	}
	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeTkhd()}, &gomp4.Tkhd{
		FullBox:    gomp4.FullBox{Flags: [3]byte{0, 0, 0x3}},
		TrackID:    TrackID,
		DurationV0: n * TicksPerFrm / (Timescale / 1000),
		Matrix:     matrix,
	}); err != nil {
		return nil, err
	}
	if err := start(gomp4.BoxTypeMdia()); err != nil {
		return nil, err
	}
	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeMdhd()}, &gomp4.Mdhd{
		Timescale: Timescale, DurationV0: n * TicksPerFrm,
	}); err != nil {
		return nil, err
	}
	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeHdlr()}, &gomp4.Hdlr{
		HandlerType: [4]byte{'v', 'i', 'd', 'e'}, Name: "VideoHandler",
	}); err != nil {
		return nil, err
	}
	if err := start(gomp4.BoxTypeMinf()); err != nil {
		return nil, err
	}
	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeVmhd()}, &gomp4.Vmhd{
		FullBox: gomp4.FullBox{Flags: [3]byte{0, 0, 0x1}},
	}); err != nil {
		return nil, err
	}
	if err := start(gomp4.BoxTypeDinf()); err != nil {
		return nil, err
	}
	if err := start(gomp4.BoxTypeDref()); err != nil {
		return nil, err
	}
	if _, err := gomp4.Marshal(w, &gomp4.Dref{EntryCount: 1}, gomp4.Context{}); err != nil {
		return nil, err
	}
	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeUrl()}, &gomp4.Url{
		FullBox: gomp4.FullBox{Flags: [3]byte{0, 0, 0x1}},
	}); err != nil {
		return nil, err
	}
	if err := end(); err != nil { // dref
		return nil, err
	}
	if err := end(); err != nil { // dinf
		return nil, err
	}
	if err := start(gomp4.BoxTypeStbl()); err != nil {
		return nil, err
	}
	if err := start(gomp4.BoxTypeStsd()); err != nil {
		return nil, err
	}
	if _, err := gomp4.Marshal(w, &gomp4.Stsd{EntryCount: 1}, gomp4.Context{}); err != nil {
		return nil, err
	}
	vse := &gomp4.VisualSampleEntry{
		SampleEntry:     gomp4.SampleEntry{DataReferenceIndex: 1},
		Width:           640,
		Height:          480,
		Horizresolution: 0x00480000,
		Vertresolution:  0x00480000,
		FrameCount:      1,
		Depth:           0x18,
		PreDefined3:     -1,
	}
	vse.SetType(gomp4.BoxTypeAvc1())
	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeAvc1()}, vse); err != nil {
		return nil, err
	}
	if err := end(); err != nil { // stsd
		return nil, err
	}
	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeStts()}, &gomp4.Stts{
		EntryCount: 1,
		Entries:    []gomp4.SttsEntry{{SampleCount: n, SampleDelta: TicksPerFrm}},
	}); err != nil {
		return nil, err
	}
	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeStsc()}, &gomp4.Stsc{
		EntryCount: 1,
		Entries:    []gomp4.StscEntry{{FirstChunk: 1, SamplesPerChunk: n, SampleDescriptionIndex: 1}},
	}); err != nil {
		return nil, err
	}
	if err := add(&gomp4.BoxInfo{Type: gomp4.BoxTypeStsz()}, &gomp4.Stsz{
		SampleCount: n, EntrySize: sizes,
	}); err != nil {
		return nil, err
	}
	// stco with placeholder; patched once the mdat offset is known.
	stcoBI, err := w.StartBox(&gomp4.BoxInfo{Type: gomp4.BoxTypeStco()})
	if err != nil {
		return nil, err
	}
	if _, err := gomp4.Marshal(w, &gomp4.Stco{
		EntryCount: 1, ChunkOffset: []uint32{0},
	}, gomp4.Context{}); err != nil {
		return nil, err
	}
	if _, err := w.EndBox(); err != nil {
		return nil, err
	}
	if err := end(); err != nil { // stbl
		return nil, err
	}
	if err := end(); err != nil { // minf
		return nil, err
	}
	if err := end(); err != nil { // mdia
		return nil, err
	}
	if err := end(); err != nil { // trak
		return nil, err
	}
	if err := end(); err != nil { // moov
		return nil, err
	}

	mdatBI, err := w.StartBox(&gomp4.BoxInfo{Type: gomp4.BoxTypeMdat()})
	if err != nil {
		return nil, err
	}
	var offsets []int64
	pos := int64(mdatBI.Offset) + int64(mdatBI.HeaderSize)
	for _, fr := range frames {
		offsets = append(offsets, pos)
		if _, err := w.Write(fr); err != nil {
			return nil, err
		}
		pos += int64(len(fr))
	}
	if _, err := w.EndBox(); err != nil { // mdat
		return nil, err
	}

	// Patch the single stco entry: box header + fullbox + entry_count = 16.
	entryPos := int64(stcoBI.Offset) + int64(stcoBI.HeaderSize) + 8
	if _, err := w.Seek(entryPos, 0); err != nil {
		return nil, err
	}
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(int64(mdatBI.Offset)+int64(mdatBI.HeaderSize)))
	if _, err := w.Write(buf[:]); err != nil {
		return nil, err
	}
	if _, err := w.Seek(0, 2); err != nil {
		return nil, err
	}
	return offsets, nil
}
