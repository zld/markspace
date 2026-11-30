// Package fixture generates every sample the regress demos consume: a
// fragmented MP4 with two video renditions and one audio track, a matching
// multi-bitrate manifest, and RTP/RTCP record streams including damaged
// variants. Nothing is read from external media files.
package fixture

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"

	fmp4 "regress/internal/mp4"
)

// Box assembles one ISO BMFF box: size, four-character type, payload.
func Box(typ string, payload ...[]byte) []byte {
	body := join(payload...)
	out := make([]byte, 8+len(body))
	binary.BigEndian.PutUint32(out, uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], body)
	return out
}

// FullBox is Box with a version byte and 24-bit flags before the payload.
func FullBox(typ string, version uint8, flags uint32, payload ...[]byte) []byte {
	body := make([]byte, 4)
	body[0] = version
	body[1] = byte(flags >> 16)
	body[2] = byte(flags >> 8)
	body[3] = byte(flags)
	return Box(typ, append([][]byte{body}, payload...)...)
}

func join(parts ...[]byte) []byte {
	var n int
	for _, p := range parts {
		n += len(p)
	}
	out := make([]byte, 0, n)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func u16(v uint16) []byte { return []byte{byte(v >> 8), byte(v)} }
func u32(v uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return b[:]
}
func u64(v uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	return b[:]
}
func s32(v int32) []byte { return u32(uint32(v)) }

// TrackSpec describes one generated track.
type TrackSpec struct {
	ID           uint32
	Kind         fmp4.TrackKind
	Timescale    uint32
	Handler      string
	SampleCount  int
	SampleTicks  uint32
	SampleBytes  int
	Width        uint16
	Height       uint16
	ChannelCount uint16
	SampleRate   uint32
	Color        *fmp4.ColorInfo
	// KeyframeEvery makes every Nth sample (0-based) a keyframe.
	KeyframeEvery int
}

// MediaSpec describes a whole generated fragmented MP4.
type MediaSpec struct {
	Fragments int
	Tracks    []TrackSpec
}

// DefaultMedia is the deterministic fixture used by the demos: one 1080p
// rendition, one 720p rendition and one stereo audio track, three one-second
// fragments.
func DefaultMedia() MediaSpec {
	return MediaSpec{
		Fragments: 3,
		Tracks: []TrackSpec{
			{
				ID: 1, Kind: fmp4.KindVideo, Timescale: 90000, Handler: "vide",
				SampleCount: 30, SampleTicks: 3000, SampleBytes: 200,
				Width: 1920, Height: 1080, KeyframeEvery: 30,
				Color: &fmp4.ColorInfo{Type: "nclx", Primaries: 1, Transfer: 1, Matrix: 1, FullRange: false},
			},
			{
				ID: 2, Kind: fmp4.KindAudio, Timescale: 48000, Handler: "soun",
				SampleCount: 50, SampleTicks: 960, SampleBytes: 40,
				ChannelCount: 2, SampleRate: 48000, KeyframeEvery: 1,
			},
			{
				ID: 3, Kind: fmp4.KindVideo, Timescale: 90000, Handler: "vide",
				SampleCount: 30, SampleTicks: 3000, SampleBytes: 100,
				Width: 1280, Height: 720, KeyframeEvery: 30,
				Color: &fmp4.ColorInfo{Type: "nclx", Primaries: 1, Transfer: 1, Matrix: 1, FullRange: false},
			},
		},
	}
}

// VideoDurationTicks is the media time one fragment of the default video
// tracks spans.
func (t TrackSpec) FragmentTicks() uint64 {
	return uint64(t.SampleCount) * uint64(t.SampleTicks)
}

// BuildMedia renders the fragmented MP4 described by spec.
func BuildMedia(spec MediaSpec) ([]byte, error) {
	if spec.Fragments <= 0 {
		return nil, fmt.Errorf("fragments must be positive, got %d", spec.Fragments)
	}
	ftyp := Box("ftyp", []byte("isom"), u32(0x200), []byte("isom"), []byte("iso6"), []byte("mp41"))
	moov := Box("moov", mvhd(spec), traks(spec), mvex(spec))
	out := join(ftyp, moov)

	// Running decode time per track across fragments.
	decode := make(map[uint32]uint64)
	for f := 0; f < spec.Fragments; f++ {
		moof, mdat, err := fragment(spec, f, decode)
		if err != nil {
			return nil, err
		}
		out = join(out, moof, mdat)
		for _, t := range spec.Tracks {
			decode[t.ID] += t.FragmentTicks()
		}
	}
	return out, nil
}

func mvhd(spec MediaSpec) []byte {
	var dur uint32
	for _, t := range spec.Tracks {
		d := uint64(spec.Fragments) * t.FragmentTicks()
		if d*1000/uint64(t.Timescale) > uint64(dur) {
			dur = uint32(d * 1000 / uint64(t.Timescale))
		}
	}
	return FullBox("mvhd", 0, 0,
		u32(0), u32(0), u32(1000), u32(dur), // timescale 1000 (ms)
		u32(0x00010000), u16(0x0100), u16(0),
		u32(0), u32(0),
		matrix(),
		make([]byte, 24),
		u32(uint32(len(spec.Tracks)+1)),
	)
}

func matrix() []byte {
	vals := []uint32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}
	var out []byte
	for _, v := range vals {
		out = append(out, u32(v)...)
	}
	return out
}

func traks(spec MediaSpec) []byte {
	var out []byte
	for _, t := range spec.Tracks {
		out = append(out, trak(spec, t)...)
	}
	return out
}

func trak(spec MediaSpec, t TrackSpec) []byte {
	dur := uint64(spec.Fragments) * t.FragmentTicks()
	tkhd := FullBox("tkhd", 0, 0x000003,
		u32(0), u32(0), u32(t.ID), u32(0), u32(uint32(dur)),
		u32(0), u32(0), u16(0), u16(0), u16(volume(t)), u16(0),
		matrix(), u32(uint32(t.Width)<<16), u32(uint32(t.Height)<<16),
	)
	mdhd := FullBox("mdhd", 0, 0,
		u32(0), u32(0), u32(t.Timescale), u32(uint32(dur)), u16(0x55c4), u16(0),
	)
	hdlr := FullBox("hdlr", 0, 0,
		u32(0), []byte(t.Handler), u32(0), u32(0), u32(0), []byte{0},
	)
	var mhd []byte
	if t.Kind == fmp4.KindVideo {
		mhd = FullBox("vmhd", 0, 1, u16(0), u16(0), u16(0), u16(0))
	} else {
		mhd = FullBox("smhd", 0, 0, u16(0), u16(0))
	}
	dinf := Box("dinf", FullBox("dref", 0, 0, u32(1), FullBox("url ", 0, 1)))
	stsd := FullBox("stsd", 0, 0, u32(1), sampleEntry(t))
	stbl := Box("stbl", stsd,
		FullBox("stts", 0, 0, u32(0)),
		FullBox("stsc", 0, 0, u32(0)),
		FullBox("stsz", 0, 0, u32(0), u32(0)),
		FullBox("stco", 0, 0, u32(0)),
	)
	minf := Box("minf", mhd, dinf, stbl)
	mdia := Box("mdia", mdhd, hdlr, minf)
	return Box("trak", tkhd, mdia)
}

func volume(t TrackSpec) uint16 {
	if t.Kind == fmp4.KindAudio {
		return 0x0100
	}
	return 0
}

func sampleEntry(t TrackSpec) []byte {
	if t.Kind == fmp4.KindVideo {
		fixed := join(
			make([]byte, 6), u16(1), // SampleEntry reserved + data reference index
			u16(0), u16(0), make([]byte, 12), // pre_defined, reserved, pre_defined2
			u16(t.Width), u16(t.Height),
			u32(0x00480000), u32(0x00480000), u32(0),
			u16(1), make([]byte, 32), u16(0x0018), u16(0xffff),
		)
		children := [][]byte{avcC()}
		if t.Color != nil {
			children = append(children, Box("colr",
				[]byte(t.Color.Type),
				u16(t.Color.Primaries), u16(t.Color.Transfer), u16(t.Color.Matrix),
				[]byte{boolByte(t.Color.FullRange)},
			))
		}
		return Box("avc1", append([][]byte{fixed}, children...)...)
	}
	// ISO AudioSampleEntry: reserved(6), data_reference_index(2),
	// version(2), revision(2), vendor(4), channelcount(2), samplesize(2),
	// pre_defined(2), reserved(2), samplerate(4, 16.16).
	fixed := join(
		make([]byte, 6), u16(1),
		u16(0), u16(0), u32(0),
		u16(t.ChannelCount), u16(16), u16(0), u16(0),
		u32(t.SampleRate<<16),
	)
	return Box("mp4a", fixed)
}

func boolByte(b bool) byte {
	if b {
		return 0x80
	}
	return 0
}

func avcC() []byte {
	// Minimal AVCDecoderConfigurationRecord: version, profile, compat,
	// level, lengthSizeMinusOne, numSPS=0, numPPS=0.
	return Box("avcC", []byte{1, 0x64, 0x00, 0x1f, 0xff, 0xe0, 0x00, 0x00})
}

func mvex(spec MediaSpec) []byte {
	var out []byte
	for _, t := range spec.Tracks {
		flags := uint32(0x000000)
		out = append(out, FullBox("trex", 0, flags,
			u32(t.ID), u32(1), u32(t.SampleTicks), u32(uint32(t.SampleBytes)),
			u32(0),
		)...)
	}
	return Box("mvex", out)
}

// fragment renders one moof and its mdat. Sample data is a deterministic
// pattern keyed by track, fragment and sample index so hashes are stable.
func fragment(spec MediaSpec, frag int, decode map[uint32]uint64) ([]byte, []byte, error) {
	// Build mdat payload first so traf data offsets can point into it.
	var mdatBody []byte
	perTrack := make(map[uint32]int64) // payload offset of each track's first sample
	for _, t := range spec.Tracks {
		perTrack[t.ID] = int64(len(mdatBody))
		for i := 0; i < t.SampleCount; i++ {
			mdatBody = append(mdatBody, sampleBytes(t, frag, i)...)
		}
	}
	mdat := Box("mdat", mdatBody)

	// First pass: build mfhd + trafs without data offsets to learn sizes.
	mfhd := FullBox("mfhd", 0, 0, u32(uint32(frag+1)))
	var trafs []byte
	for _, t := range spec.Tracks {
		trafs = append(trafs, traf(t, frag, decode[t.ID], 0)...)
	}
	moof := Box("moof", mfhd, trafs)
	// mdat payload begins after moof and the mdat header.
	payloadStart := int64(len(moof)) + 8
	// Second pass: set each traf's data offset relative to the moof start.
	trafs = nil
	for _, t := range spec.Tracks {
		dataOffset := payloadStart + perTrack[t.ID]
		trafs = append(trafs, traf(t, frag, decode[t.ID], dataOffset)...)
	}
	moof = Box("moof", mfhd, trafs)
	if int64(len(moof))+8 != payloadStart {
		return nil, nil, fmt.Errorf("moof size drifted between passes")
	}
	return moof, mdat, nil
}

// traf builds one track fragment with per-sample duration, size and flags.
func traf(t TrackSpec, frag int, base uint64, dataOffset int64) []byte {
	tfhd := FullBox("tfhd", 0, 0x020000, u32(t.ID)) // default-base-is-moof
	tfdt := FullBox("tfdt", 1, 0, u64(base))
	var entry []byte
	for i := 0; i < t.SampleCount; i++ {
		flags := uint32(0x01010000) // delta=1, depends_on=1, non-sync
		if t.KeyframeEvery > 0 && i%t.KeyframeEvery == 0 {
			flags = 0x02000000 // depends_on=2 (I-frame), sync
		}
		entry = append(entry, u32(t.SampleTicks)...)
		entry = append(entry, u32(uint32(t.SampleBytes))...)
		entry = append(entry, u32(flags)...)
	}
	trun := FullBox("trun", 0, 0x000701, u32(uint32(t.SampleCount)), s32(int32(dataOffset)), entry)
	return Box("traf", tfhd, tfdt, trun)
}

// sampleBytes is a stable pseudo-random payload for one sample.
func sampleBytes(t TrackSpec, frag, i int) []byte {
	out := make([]byte, t.SampleBytes)
	seed := uint32(t.ID)*2654435761 + uint32(frag)*40503 + uint32(i)*97
	for j := range out {
		seed = seed*1664525 + 1013904223
		out[j] = byte(seed >> 24)
	}
	return out
}

// WriteMedia builds and writes media.m4s plus the matching manifest.
func WriteMedia(dir string, spec MediaSpec) (mediaPath, manifestPath string, err error) {
	data, err := BuildMedia(spec)
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	mediaPath = filepath.Join(dir, "media.m4s")
	if err := os.WriteFile(mediaPath, data, 0o644); err != nil {
		return "", "", err
	}
	manifestPath = filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestJSON(spec), 0o644); err != nil {
		return "", "", err
	}
	return mediaPath, manifestPath, nil
}
