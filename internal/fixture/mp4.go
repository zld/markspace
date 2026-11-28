package fixture

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	mp4 "github.com/abema/go-mp4"
)

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func writeManifest(dir string, m *Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(filepath.Join(dir, ManifestFile), data, 0o644)
}

// ReadManifest loads a manifest written by Generate.
func ReadManifest(dir string) (Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// buildMP4 writes a minimal but structurally valid MP4 carrying the video
// bitstream in mdat. Leaf boxes are serialized by go-mp4's Marshal; container
// boxes (which carry no fields in go-mp4) are assembled by hand around them.
// The sync sample table matches the raw bitstream; corruptions are injected
// deliberately by the Corrupt step, never shipped by the clean generator.
func buildMP4(video []byte, spec Spec) []byte {
	frameCount := spec.Frames
	per := len(video) / frameCount
	sampleSize := make([]uint32, frameCount)
	var syncSamples []uint32
	for i := 0; i < frameCount; i++ {
		sampleSize[i] = uint32(per)
		if i%spec.KeyInterval == 0 {
			syncSamples = append(syncSamples, uint32(i+1))
		}
	}

	ftyp := leaf(&mp4.Ftyp{
		MajorBrand:       [4]byte{'i', 's', 'o', 'm'},
		MinorVersion:     0x200,
		CompatibleBrands: []mp4.CompatibleBrandElem{{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}}},
	})
	mdat := leaf(&mp4.Mdat{Data: video})

	stbl := container(mp4.BoxTypeStbl(),
		emptyStsd(),
		leaf(&mp4.Stts{
			EntryCount: 1,
			Entries:    []mp4.SttsEntry{{SampleCount: uint32(frameCount), SampleDelta: uint32(spec.FrameDurationTicks())}},
		}),
		leaf(&mp4.Stss{EntryCount: uint32(len(syncSamples)), SampleNumber: syncSamples}),
		leaf(&mp4.Stsz{SampleCount: uint32(frameCount), EntrySize: sampleSize}),
	)
	minf := container(mp4.BoxTypeMinf(),
		leaf(&mp4.Vmhd{FullBox: mp4.FullBox{Flags: [3]byte{0x00, 0x00, 0x01}}}),
		container(mp4.BoxTypeDinf(), emptyDref()),
		stbl,
	)
	mdia := container(mp4.BoxTypeMdia(),
		leaf(&mp4.Mdhd{
			Timescale:  VideoTicksPerSecond,
			DurationV0: uint32(int64(frameCount) * spec.FrameDurationTicks()),
			Language:   [3]byte{0x55, 0xc4, 0x00},
		}),
		leaf(&mp4.Hdlr{HandlerType: [4]byte{'v', 'i', 'd', 'e'}, Name: "VideoHandler\x00"}),
		minf,
	)
	trak := container(mp4.BoxTypeTrak(),
		leaf(&mp4.Tkhd{
			FullBox:    mp4.FullBox{Flags: [3]byte{0x00, 0x00, 0x07}},
			TrackID:    1,
			DurationV0: uint32(int64(frameCount) * 1000 / int64(spec.FPS)),
			Matrix:     identityMatrix(),
			Width:      uint32(spec.Width) << 16,
			Height:     uint32(spec.Height) << 16,
		}),
		mdia,
	)
	moov := container(mp4.BoxTypeMoov(),
		leaf(&mp4.Mvhd{
			Timescale:   1000,
			DurationV0:  uint32(spec.Seconds * 1000),
			Rate:        0x00010000,
			Volume:      0x0100,
			Matrix:      identityMatrix(),
			NextTrackID: 2,
		}),
		trak,
	)
	var out bytes.Buffer
	out.Write(ftyp)
	out.Write(moov)
	out.Write(mdat)
	return out.Bytes()
}

// leaf serializes a go-mp4 box with its 8-byte header.
func leaf(b mp4.IImmutableBox) []byte {
	var payload bytes.Buffer
	n, err := mp4.Marshal(&payload, b, mp4.Context{})
	if err != nil {
		panic(err)
	}
	return boxWithPayload(b.GetType(), payload.Bytes()[:n])
}

// container concatenates children under one header.
func container(t mp4.BoxType, children ...[]byte) []byte {
	var payload bytes.Buffer
	for _, c := range children {
		payload.Write(c)
	}
	return boxWithPayload(t, payload.Bytes())
}

func boxWithPayload(t mp4.BoxType, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(len(out)))
	copy(out[4:8], t[:])
	copy(out[8:], payload)
	return out
}

func identityMatrix() [9]int32 {
	return [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}
}

// emptyStsd is a valid stsd with a single minimal VisualSampleEntry. go-mp4
// has no field definition for avc1 entries, so the entry is assembled as raw
// bytes; the probe does not descend into it.
func emptyStsd() []byte {
	entry := make([]byte, 78)
	binary.BigEndian.PutUint32(entry[16:], 0x01) // width<<16 placeholder
	return boxWithPayload(mp4.BoxTypeStsd(), append([]byte{0, 0, 0, 0, 0, 0, 0, 1}, entry...))
}

// emptyDref is a valid dref holding one self-contained url entry.
func emptyDref() []byte {
	url := boxWithPayload(mp4.BoxTypeUrl(), []byte{0, 0, 0, 1})
	return boxWithPayload(mp4.BoxTypeDref(), append([]byte{0, 0, 0, 0, 0, 0, 0, 1}, url...))
}
