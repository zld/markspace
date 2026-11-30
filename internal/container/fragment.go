// Package container wraps recovered fragment bytes into fragmented MP4 and
// independently inspects the result. Every fragment gets one moof/mdat pair,
// a 64-bit base media decode time on the unified scale, and a free box that
// carries the fragment's SHA-256 digest so a later verification can recompute
// it from the mdat payload without trusting any stored value.
package container

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/abema/go-mp4"

	"mediad/internal/model"
)

// Timescale written into mvhd; matches the unified clock rate.
const Timescale uint32 = 90000

// metaMagic prefixes the structured digest stored in the free box.
var metaMagic = [4]byte{'M', 'D', 'R', 'T'}

var (
	// ErrNoDigest means an inspected fragment carried no digest box.
	ErrNoDigest = errors.New("container: fragment digest box missing")
	// ErrDigestMismatch means the recomputed mdat checksum disagrees with
	// the digest recorded in the fragment.
	ErrDigestMismatch = errors.New("container: recomputed fragment checksum mismatch")
)

// FragmentSpec describes one fragment to encapsulate.
type FragmentSpec struct {
	Index               int
	TrackID             uint32
	BaseMediaDecodeTime uint64
	Data                []byte
	HasLoss             bool
	// Checksum is the expected hex SHA-256 of Data; when empty it is
	// computed here.
	Checksum string
}

// FragmentInfo is the independently inspected result of a fragment.
type FragmentInfo struct {
	Index               int
	TrackID             uint32
	HasLoss             bool
	MoofCount           int
	SampleCount         uint32
	DataLen             int
	BaseMediaDecodeTime uint64
	Checksum            string // hex SHA-256 recomputed from mdat
}

func brand() [4]byte { return [4]byte{'i', 's', 'o', '5'} }

// BuildFragment assembles one fragmented MP4 in a local temp file and returns
// its bytes. A first measurement pass sizes the moof so trun's data offset is
// exact; only the second pass is kept.
func BuildFragment(spec FragmentSpec) ([]byte, error) {
	if spec.TrackID == 0 {
		spec.TrackID = 1
	}
	if spec.Checksum == "" {
		sum := sha256.Sum256(spec.Data)
		spec.Checksum = hex.EncodeToString(sum[:])
	}
	if _, err := hex.DecodeString(spec.Checksum); err != nil || len(spec.Checksum) != 64 {
		return nil, model.NewError(model.StageContainer, "invalid fragment checksum", err)
	}

	tmp, err := os.CreateTemp("", "mediad-frag-*.mp4")
	if err != nil {
		return nil, model.NewError(model.StageContainer, "temp create failed: "+err.Error(), err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	defer tmp.Close()

	moofSize, err := measureMoof(spec)
	if err != nil {
		return nil, err
	}
	if err := writeFragment(tmp, spec, moofSize); err != nil {
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		return nil, model.NewError(model.StageContainer, "fsync failed: "+err.Error(), err)
	}
	raw, err := os.ReadFile(tmpName)
	if err != nil {
		return nil, model.NewError(model.StageContainer, "readback failed: "+err.Error(), err)
	}
	return raw, nil
}

// WriteFile builds a fragment and atomically installs it at path via a
// same-directory temp file and rename.
func WriteFile(path string, spec FragmentSpec) error {
	raw, err := BuildFragment(spec)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return model.NewError(model.StageContainer, "mkdir failed: "+err.Error(), err)
	}
	out, err := os.CreateTemp(dir, ".frag-*.tmp")
	if err != nil {
		return model.NewError(model.StageContainer, "temp create failed: "+err.Error(), err)
	}
	tmpName := out.Name()
	if _, err := out.Write(raw); err != nil {
		out.Close()
		_ = os.Remove(tmpName)
		return model.NewError(model.StageContainer, "temp write failed: "+err.Error(), err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpName)
		return model.NewError(model.StageContainer, "temp close failed: "+err.Error(), err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return model.NewError(model.StageContainer, "atomic rename failed: "+err.Error(), err)
	}
	return nil
}

func writeFtyp(w *mp4.Writer) error {
	start, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeFtyp()})
	if err != nil {
		return err
	}
	ftyp := &mp4.Ftyp{
		MajorBrand:   brand(),
		MinorVersion: 0x200,
		CompatibleBrands: []mp4.CompatibleBrandElem{
			{CompatibleBrand: brand()},
			{CompatibleBrand: [4]byte{'m', 'p', '4', '1'}},
		},
	}
	if _, err := mp4.Marshal(w, ftyp, start.Context); err != nil {
		return err
	}
	_, err = w.EndBox()
	return err
}

func writeMoov(w *mp4.Writer, trackID uint32) error {
	start, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMoov()})
	if err != nil {
		return err
	}
	ctx := start.Context

	mvhd := &mp4.Mvhd{Timescale: Timescale, Rate: 0x00010000, Volume: 0x0100,
		Matrix:      [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000},
		NextTrackID: 2}
	if err := marshalChild(w, ctx, mp4.BoxTypeMvhd(), mvhd); err != nil {
		return err
	}

	// mvex/trex declares the track as fragmented with defaults.
	mvexStart, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMvex()})
	if err != nil {
		return err
	}
	trex := &mp4.Trex{TrackID: trackID, DefaultSampleDescriptionIndex: 1,
		DefaultSampleDuration: 1, DefaultSampleSize: 0, DefaultSampleFlags: 0}
	if err := marshalChild(w, mvexStart.Context, mp4.BoxTypeTrex(), trex); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}

	// free box with the structured digest is appended later by the caller's
	// moof-level writer; here just close moov.
	_, err = w.EndBox()
	return err
}

func marshalChild(w *mp4.Writer, ctx mp4.Context, typ mp4.BoxType, box mp4.IImmutableBox) error {
	bi, err := w.StartBox(&mp4.BoxInfo{Type: typ, Context: ctx})
	if err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, box, bi.Context); err != nil {
		return err
	}
	_, err = w.EndBox()
	return err
}

// measureMoof writes one moof to a throwaway seeker to learn its serialized
// size, needed for trun's exact data offset.
func measureMoof(spec FragmentSpec) (uint64, error) {
	var buf bytes.Buffer
	ws := newCountingSeeker(&buf)
	w := mp4.NewWriter(ws)
	if err := writeMoofBox(w, spec, 0); err != nil {
		return 0, err
	}
	return uint64(ws.position), nil
}

func writeMoofBox(w *mp4.Writer, spec FragmentSpec, dataOffset uint32) error {
	moof, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMoof()})
	if err != nil {
		return err
	}
	ctx := moof.Context

	mfhd := &mp4.Mfhd{SequenceNumber: uint32(spec.Index) + 1}
	if err := marshalChild(w, ctx, mp4.BoxTypeMfhd(), mfhd); err != nil {
		return err
	}

	traf, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeTraf()})
	if err != nil {
		return err
	}
	trafCtx := traf.Context

	tfhd := &mp4.Tfhd{TrackID: spec.TrackID}
	tfhd.AddFlag(mp4.TfhdDefaultBaseIsMoof)
	if err := marshalChild(w, trafCtx, mp4.BoxTypeTfhd(), tfhd); err != nil {
		return err
	}

	tfdt := &mp4.Tfdt{}
	tfdt.SetVersion(1)
	tfdt.BaseMediaDecodeTimeV1 = spec.BaseMediaDecodeTime
	if err := marshalChild(w, trafCtx, mp4.BoxTypeTfdt(), tfdt); err != nil {
		return err
	}

	trun := &mp4.Trun{SampleCount: 1, DataOffset: int32(dataOffset)}
	trun.AddFlag(0x000001) // data-offset-present
	trun.AddFlag(0x000200) // sample-size-present
	trun.Entries = []mp4.TrunEntry{{SampleSize: uint32(len(spec.Data))}}
	if err := marshalChild(w, trafCtx, mp4.BoxTypeTrun(), trun); err != nil {
		return err
	}

	if _, err := w.EndBox(); err != nil { // traf
		return err
	}
	_, err = w.EndBox() // moof
	return err
}

func writeFragment(ws io.WriteSeeker, spec FragmentSpec, moofSize uint64) error {
	w := mp4.NewWriter(ws)
	if err := writeFtyp(w); err != nil {
		return err
	}
	if err := writeMoov(w, spec.TrackID); err != nil {
		return err
	}
	// mdat payload begins after the whole moof and the 8-byte mdat header.
	dataOffset := uint32(moofSize) + 8
	if err := writeMoofBox(w, spec, dataOffset); err != nil {
		return err
	}

	mdatStart, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMdat()})
	if err != nil {
		return err
	}
	mdat := &mp4.Mdat{Data: append([]byte(nil), spec.Data...)}
	if _, err := mp4.Marshal(w, mdat, mdatStart.Context); err != nil {
		return err
	}
	if _, err := w.EndBox(); err != nil {
		return err
	}

	// Trailing free box carries the structured digest and loss marker.
	meta, err := encodeMeta(spec)
	if err != nil {
		return err
	}
	freeStart, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeFree()})
	if err != nil {
		return err
	}
	if _, err := mp4.Marshal(w, &mp4.Free{Data: meta}, freeStart.Context); err != nil {
		return err
	}
	_, err = w.EndBox()
	return err
}

// encodeMeta frames the digest stored inside the free box:
// "MDRT" | version u8 | hasLoss u8 | index u32 | checksum 32 bytes.
func encodeMeta(spec FragmentSpec) ([]uint8, error) {
	sum, err := hex.DecodeString(spec.Checksum)
	if err != nil || len(sum) != 32 {
		return nil, model.NewError(model.StageContainer, "invalid digest encoding", err)
	}
	buf := make([]byte, 0, 4+1+1+4+32)
	buf = append(buf, metaMagic[:]...)
	buf = append(buf, 1) // metadata version
	if spec.HasLoss {
		buf = append(buf, 1)
	} else {
		buf = append(buf, 0)
	}
	tmp := make([]byte, 4)
	binary.BigEndian.PutUint32(tmp, uint32(spec.Index))
	buf = append(buf, tmp...)
	buf = append(buf, sum...)
	return buf, nil
}

// countingSeeker is an in-memory io.WriteSeeker for the measurement pass.
type countingSeeker struct {
	buf      *bytes.Buffer
	position int64
}

func newCountingSeeker(b *bytes.Buffer) *countingSeeker { return &countingSeeker{buf: b} }

func (c *countingSeeker) Write(p []byte) (int, error) {
	n, err := c.buf.Write(p)
	c.position += int64(n)
	return n, err
}

func (c *countingSeeker) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		c.position = offset
	case io.SeekCurrent:
		c.position += offset
	case io.SeekEnd:
		c.position = int64(c.buf.Len()) + offset
	}
	// Measurement never rewrites; seeking is only used to track positions.
	if c.position < 0 {
		return 0, errors.New("negative seek")
	}
	return c.position, nil
}
