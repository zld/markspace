// Package fixture generates deterministic sample media, subtitles and RTP
// captures entirely in Go. Nothing is read from external files; every byte
// is produced from the function arguments so demos are reproducible.
package fixture

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"

	mp4lib "github.com/abema/go-mp4"

	"archivectl/internal/clock"
)

// BoxWriter wraps go-mp4's writer with small helpers.
type BoxWriter struct {
	w *mp4lib.Writer
}

// NewBoxWriter starts writing an MP4 to out.
func NewBoxWriter(out io.WriteSeeker) *BoxWriter { return &BoxWriter{w: mp4lib.NewWriter(out)} }

// Start opens a box of the given type.
func (bw *BoxWriter) Start(t mp4lib.BoxType) (*mp4lib.BoxInfo, error) {
	return bw.w.StartBox(&mp4lib.BoxInfo{Type: t})
}

// End closes the most recent box.
func (bw *BoxWriter) End() error {
	_, err := bw.w.EndBox()
	return err
}

// Put marshals a box payload into the current parent.
func (bw *BoxWriter) Put(b mp4lib.IImmutableBox) error {
	_, err := mp4lib.Marshal(bw.w, b, mp4lib.Context{})
	return err
}

// Write writes raw bytes.
func (bw *BoxWriter) Write(p []byte) (int, error) { return bw.w.Write(p) }

// Seek moves the cursor.
func (bw *BoxWriter) Seek(off int64, whence int) (int64, error) { return bw.w.Seek(off, whence) }

// VideoSpec describes a synthetic MP4 written by WriteMP4.
type VideoSpec struct {
	Width      uint16
	Height     uint16
	FPS        clock.Rate
	Frames     uint32
	Timescale  uint32 // media timescale; defaults to 90000
	SampleSize uint32 // bytes per synthetic sample
	// DurationOverride lets tests write a wrong mvhd duration.
	DurationOverride *uint64
	// TruncateAt, when > 0, cuts the finished file to that many bytes.
	TruncateAt int64
	// ExtraFreeBytes adds a free box after ftyp to shift offsets.
	ExtraFreeBytes int
	// ReorderMoovAfterMdat writes mdat before moov (non-fast-start). The
	// essence bytes and their order in the file are unchanged; only the
	// container layout differs.
	ReorderMoovAfterMdat bool
	// UdtaTag, when set, adds a udta/meta free-form tag so the metadata
	// digest changes without touching essence or layout.
	UdtaTag string
	// SampleJitterPct varies each sample's size deterministically by up to
	// this percentage around SampleSize, so a measured bitrate differs
	// slightly from the nominal encode target (as real encodes do).
	SampleJitterPct uint32
}

// NominalBitrateBps is the declared encode bitrate implied by the spec:
// sample size times frames per second.
func (v VideoSpec) NominalBitrateBps() float64 {
	fps := float64(v.FPS.Num) / float64(v.FPS.Den)
	return float64(v.SampleSize) * 8 * fps
}

// sampleSizes returns the per-frame size schedule, applying deterministic
// jitter when requested. The mean is SampleSize, so the measured bitrate is
// close to the nominal target without being identical.
func sampleSizes(spec VideoSpec) []uint32 {
	sizes := make([]uint32, spec.Frames)
	if spec.SampleJitterPct == 0 {
		for i := range sizes {
			sizes[i] = spec.SampleSize
		}
		return sizes
	}
	x := uint32(0x9E3779B9) ^ spec.SampleSize
	top := uint64(spec.SampleJitterPct)
	for i := range sizes {
		x = x*1664525 + 1013904223
		// Map into [-jitter, +jitter] percent deterministically.
		if top == 0 {
			sizes[i] = spec.SampleSize
			continue
		}
		delta := int64(uint64(x>>8) % (2*top + 1))
		delta -= int64(top)
		v := int64(spec.SampleSize) * (100 + delta) / 100
		if v < 1 {
			v = 1
		}
		sizes[i] = uint32(v)
	}
	return sizes
}

// WriteMP4 writes a valid fast-start MP4 with one video track and returns the
// path and a fingerprint of the essence payload. Samples are synthetic bytes
// derived from their index so content changes are detectable.
func WriteMP4(path string, spec VideoSpec) error {
	if spec.FPS.Num <= 0 || spec.FPS.Den <= 0 {
		spec.FPS = clock.Rate25
	}
	if spec.Timescale == 0 {
		spec.Timescale = 90000
	}
	if spec.SampleSize == 0 {
		spec.SampleSize = 256
	}
	if spec.Frames == 0 {
		spec.Frames = 25
	}

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	deltas, duration := frameDeltas(spec)
	mdatBytes := int64(spec.SampleSize) * int64(spec.Frames)

	bw := NewBoxWriter(f)
	// ftyp
	if err := writeFtyp(bw); err != nil {
		return err
	}
	if spec.ExtraFreeBytes > 0 {
		if err := writeFree(bw, spec.ExtraFreeBytes); err != nil {
			return err
		}
	}

	payloadStart, err := writeBody(bw, spec, deltas, duration)
	if err != nil {
		return err
	}

	mdatSlots, err := buildSampleOffsets(spec, payloadStart)
	if err != nil {
		return err
	}
	_ = mdatBytes
	if err := f.Sync(); err != nil {
		return err
	}
	if err := patchStco(f, mdatSlots); err != nil {
		return err
	}
	if spec.TruncateAt > 0 {
		if err := truncateFile(f, spec.TruncateAt); err != nil {
			return err
		}
	}
	return nil
}

// writeMoovWithUdta writes moov, appending an optional udta tag.
func writeMoovWithUdta(bw *BoxWriter, spec VideoSpec, deltas []uint32, duration uint64) error {
	if spec.UdtaTag == "" {
		return writeMoov(bw, spec, deltas, duration)
	}
	// Reuse writeMoov's body by writing it, then append udta as a sibling of
	// trak inside moov. To keep the code simple and the layout explicit we
	// write a minimal moov wrapper here and delegate the non-udta boxes.
	if _, err := bw.Start(mp4lib.BoxTypeMoov()); err != nil {
		return err
	}
	if err := writeMoovChildren(bw, spec, deltas, duration); err != nil {
		return err
	}
	if _, err := bw.Start(mp4lib.BoxTypeUdta()); err != nil {
		return err
	}
	if err := writeRawBox(bw, "tags", []byte(spec.UdtaTag)); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	return bw.End()
}

// writeRawBox writes a leaf box with an arbitrary four-character type and a
// raw payload. It is used for free-form metadata that go-mp4 does not model.
func writeRawBox(bw *BoxWriter, boxType string, payload []byte) error {
	if len(boxType) != 4 {
		return fmt.Errorf("box type %q must be four characters", boxType)
	}
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(8+len(payload)))
	copy(hdr[4:8], boxType)
	if _, err := bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := bw.Write(payload); err != nil {
		return err
	}
	return nil
}

// writeBody emits mdat and moov in the order the spec requests and returns
// the mdat payload offset used to patch stco.
func writeBody(bw *BoxWriter, spec VideoSpec, deltas []uint32, duration uint64) (int64, error) {
	if spec.ReorderMoovAfterMdat {
		payloadStart, err := writeMdat(bw, spec)
		if err != nil {
			return 0, err
		}
		if err := writeMoovWithUdta(bw, spec, deltas, duration); err != nil {
			return 0, err
		}
		return payloadStart, nil
	}
	if err := writeMoovWithUdta(bw, spec, deltas, duration); err != nil {
		return 0, err
	}
	return writeMdat(bw, spec)
}

func writeMdat(bw *BoxWriter, spec VideoSpec) (int64, error) {
	mdat, err := bw.Start(mp4lib.BoxTypeMdat())
	if err != nil {
		return 0, err
	}
	payloadStart := int64(mdat.Offset + mdat.HeaderSize)
	sizes := sampleSizes(spec)
	for i := uint32(0); i < spec.Frames; i++ {
		sample := make([]byte, sizes[i])
		fillSample(sample, i, sizes[i])
		if _, err := bw.Write(sample); err != nil {
			return 0, err
		}
	}
	if err := bw.End(); err != nil {
		return 0, err
	}
	return payloadStart, nil
}

func frameDeltas(spec VideoSpec) ([]uint32, uint64) {
	// Each frame lasts FPS.Den/FPS.Num seconds = Timescale*Den/Num ticks.
	num := uint64(spec.Timescale) * uint64(spec.FPS.Den)
	den := uint64(spec.FPS.Num)
	base := num / den
	rem := num % den
	deltas := make([]uint32, spec.Frames)
	var acc uint64
	var total uint64
	for i := range deltas {
		d := base
		acc += rem
		if acc >= den {
			d++
			acc -= den
		}
		deltas[i] = uint32(d)
		total += d
	}
	return deltas, total
}

func fillSample(dst []byte, index uint32, size uint32) {
	for i := uint32(0); i < size; i++ {
		dst[i] = byte((index*31 + i*7) % 251)
	}
}

func writeFtyp(bw *BoxWriter) error {
	if _, err := bw.Start(mp4lib.BoxTypeFtyp()); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.Ftyp{
		MajorBrand:   [4]byte{'i', 's', 'o', 'm'},
		MinorVersion: 512,
		CompatibleBrands: []mp4lib.CompatibleBrandElem{
			{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}},
			{CompatibleBrand: [4]byte{'i', 's', 'o', '2'}},
		},
	}); err != nil {
		return err
	}
	return bw.End()
}

func writeFree(bw *BoxWriter, size int) error {
	bi, err := bw.Start(mp4lib.BoxTypeFree())
	if err != nil {
		return err
	}
	_ = bi
	pad := make([]byte, size)
	if _, err := bw.Write(pad); err != nil {
		return err
	}
	return bw.End()
}

func writeMoov(bw *BoxWriter, spec VideoSpec, deltas []uint32, duration uint64) error {
	if _, err := bw.Start(mp4lib.BoxTypeMoov()); err != nil {
		return err
	}
	if err := writeMoovChildren(bw, spec, deltas, duration); err != nil {
		return err
	}
	return bw.End()
}

// writeMoovChildren writes mvhd and trak into the open moov box.
func writeMoovChildren(bw *BoxWriter, spec VideoSpec, deltas []uint32, duration uint64) error {
	mvhdDur := duration
	if spec.DurationOverride != nil {
		mvhdDur = *spec.DurationOverride
	}
	if _, err := bw.Start(mp4lib.BoxTypeMvhd()); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.Mvhd{
		Timescale:   spec.Timescale,
		DurationV0:  uint32(mvhdDur),
		Rate:        0x00010000,
		Volume:      0x0100,
		Matrix:      unitMatrix,
		NextTrackID: 2,
	}); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}

	if _, err := bw.Start(mp4lib.BoxTypeTrak()); err != nil {
		return err
	}
	if _, err := bw.Start(mp4lib.BoxTypeTkhd()); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.Tkhd{
		TrackID:    1,
		DurationV0: uint32(duration),
		Volume:     0,
		Matrix:     unitMatrix,
		Width:      uint32(spec.Width) << 16,
		Height:     uint32(spec.Height) << 16,
	}); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	if _, err := bw.Start(mp4lib.BoxTypeMdia()); err != nil {
		return err
	}
	if _, err := bw.Start(mp4lib.BoxTypeMdhd()); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.Mdhd{
		Timescale:  spec.Timescale,
		DurationV0: uint32(duration),
		Language:   [3]byte{'u', 'n', 'd'},
	}); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	if _, err := bw.Start(mp4lib.BoxTypeHdlr()); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.Hdlr{HandlerType: [4]byte{'v', 'i', 'd', 'e'}, Name: "VideoHandler"}); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	if _, err := bw.Start(mp4lib.BoxTypeMinf()); err != nil {
		return err
	}
	if _, err := bw.Start(mp4lib.BoxTypeVmhd()); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.Vmhd{}); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	if err := writeStbl(bw, spec, deltas); err != nil {
		return err
	}
	if err := bw.End(); err != nil { // minf
		return err
	}
	if err := bw.End(); err != nil { // mdia
		return err
	}
	return bw.End() // trak
}

var unitMatrix = [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}

func writeStbl(bw *BoxWriter, spec VideoSpec, deltas []uint32) error {
	if _, err := bw.Start(mp4lib.BoxTypeStbl()); err != nil {
		return err
	}
	if _, err := bw.Start(mp4lib.BoxTypeStsd()); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.Stsd{EntryCount: 1}); err != nil {
		return err
	}
	if _, err := bw.Start(mp4lib.StrToBoxType("avc1")); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.VisualSampleEntry{
		SampleEntry: mp4lib.SampleEntry{
			AnyTypeBox:         mp4lib.AnyTypeBox{Type: mp4lib.StrToBoxType("avc1")},
			DataReferenceIndex: 1,
		},
		Width:           spec.Width,
		Height:          spec.Height,
		Horizresolution: 0x00480000,
		Vertresolution:  0x00480000,
		FrameCount:      1,
		Depth:           0x0018,
		PreDefined3:     -1,
	}); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	// stts: collapse equal deltas into run-length entries.
	entries := collapseDeltas(deltas)
	if _, err := bw.Start(mp4lib.BoxTypeStts()); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.Stts{EntryCount: uint32(len(entries)), Entries: entries}); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	// stsc: one sample per chunk.
	if _, err := bw.Start(mp4lib.BoxTypeStsc()); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.Stsc{EntryCount: 1, Entries: []mp4lib.StscEntry{{FirstChunk: 1, SamplesPerChunk: 1, SampleDescriptionIndex: 1}}}); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	sizes := sampleSizes(spec)
	if _, err := bw.Start(mp4lib.BoxTypeStsz()); err != nil {
		return err
	}
	if err := bw.Put(&mp4lib.Stsz{SampleCount: uint32(len(sizes)), EntrySize: sizes}); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	if _, err := bw.Start(mp4lib.BoxTypeStco()); err != nil {
		return err
	}
	offsets := make([]uint32, spec.Frames)
	if err := bw.Put(&mp4lib.Stco{EntryCount: uint32(len(offsets)), ChunkOffset: offsets}); err != nil {
		return err
	}
	if err := bw.End(); err != nil {
		return err
	}
	return bw.End() // stbl
}

func collapseDeltas(deltas []uint32) []mp4lib.SttsEntry {
	var out []mp4lib.SttsEntry
	for _, d := range deltas {
		if n := len(out); n > 0 && out[n-1].SampleDelta == d {
			out[n-1].SampleCount++
			continue
		}
		out = append(out, mp4lib.SttsEntry{SampleCount: 1, SampleDelta: d})
	}
	return out
}

func buildSampleOffsets(spec VideoSpec, payloadStart int64) ([]uint32, error) {
	sizes := sampleSizes(spec)
	offsets := make([]uint32, spec.Frames)
	cur := payloadStart
	for i := range offsets {
		if cur < 0 || cur > int64(^uint32(0)) {
			return nil, fmt.Errorf("sample offset %d does not fit in stco", cur)
		}
		offsets[i] = uint32(cur)
		cur += int64(sizes[i])
	}
	return offsets, nil
}

// patchStco rewrites every stco table with the given offsets.
func patchStco(f *os.File, offsets []uint32) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	found := false
	for i := 0; i+16 <= len(data); {
		if string(data[i+4:i+8]) != "stco" {
			i++
			continue
		}
		// payload: version+flags(4) entryCount(4) offsets...
		countOff := i + 12
		if countOff+4 > len(data) {
			break
		}
		count := int(binary.BigEndian.Uint32(data[countOff : countOff+4]))
		table := countOff + 4
		if table+count*4 > len(data) || count != len(offsets) {
			return fmt.Errorf("stco table mismatch at %d: count=%d want %d", i, count, len(offsets))
		}
		for k := 0; k < count; k++ {
			binary.BigEndian.PutUint32(data[table+k*4:], offsets[k])
		}
		found = true
		i = table + count*4
	}
	if !found {
		return fmt.Errorf("stco box not found")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Truncate(int64(len(data)))
}

func truncateFile(f *os.File, size int64) error {
	return f.Truncate(size)
}

// DigestFile returns the SHA-256 of a file.
func DigestFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// WriteFile creates dir/path with contents.
func WriteFile(dir, name string, data []byte) (string, error) {
	full := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", err
	}
	return full, os.WriteFile(full, data, 0o644)
}
