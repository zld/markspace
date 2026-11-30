package fixture

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"

	mp4 "github.com/abema/go-mp4"
)

func writeGood(path string, specs []spec, honest bool) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	m := newMovWriter(f)

	// ftyp
	if err := m.start("ftyp"); err != nil {
		return err
	}
	if err := m.leaf(&mp4.Ftyp{
		MajorBrand:       mp4.BrandQT(),
		MinorVersion:     0,
		CompatibleBrands: []mp4.CompatibleBrandElem{{CompatibleBrand: mp4.BrandQT()}, {CompatibleBrand: [4]byte(mp4.StrToBoxType("iso4"))}},
	}); err != nil {
		return err
	}
	if err := m.end(); err != nil {
		return err
	}

	// mdat: force 64-bit largesize to exercise extended boxes.
	if err := m.startLarge("mdat"); err != nil {
		return err
	}
	payloadOffsets := make([][]int64, len(specs))
	for ti, sp := range specs {
		for _, p := range sp.payloads {
			pos, err := f.Seek(0, io.SeekCurrent)
			if err != nil {
				return err
			}
			payloadOffsets[ti] = append(payloadOffsets[ti], pos)
			if _, err := f.Write(p); err != nil {
				return err
			}
		}
	}
	if err := m.end(); err != nil {
		return err
	}

	// moov
	if err := m.container("moov", func() error { return writeMoov(m, f, specs, payloadOffsets, honest) }); err != nil {
		return err
	}
	return f.Sync()
}

func writeMoov(m *movWriter, f *os.File, specs []spec, offsets [][]int64, honest bool) error {
	var totalDur uint64
	for _, sp := range specs {
		var trackDur uint64
		for _, d := range sp.dur {
			trackDur += d
		}
		// sum track durations rescaled into the 90kHz movie timescale
		d, err := uintRescale(trackDur, sp.timescale, 90000)
		if err != nil {
			return err
		}
		totalDur += d
	}
	if err := m.box("mvhd", &mp4.Mvhd{
		Timescale: 90000, DurationV0: uint32(totalDur),
		Rate: 0x00010000, Volume: 0x0100, NextTrackID: uint32(len(specs) + 1),
		Matrix: identityMatrix(),
	}); err != nil {
		return err
	}
	for ti, sp := range specs {
		if err := writeTrak(m, sp, offsets[ti], honest); err != nil {
			return err
		}
	}
	return nil
}

// SampleDigest exposes the expected payload hash for a generated sample so
// tests can assert remux byte identity without re-deriving it.
func SampleDigest(media string, trackID uint32, idx, size int) string {
	sum := sha256.Sum256(deterministicSample(media, trackID, idx, size))
	return hex.EncodeToString(sum[:])
}

func uintRescale(v uint64, src, dst uint32) (uint64, error) {
	// local exact rational conversion (generator stays dependency-light)
	out := v * uint64(dst) / uint64(src)
	if v > 0 && out == 0 {
		out = 1
	}
	return out, nil
}

func identityMatrix() [9]int32 {
	return [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}
}

func writeTrak(m *movWriter, sp spec, offsets []int64, honest bool) error {
	return m.container("trak", func() error {
		var trackDur uint64
		for _, d := range sp.dur {
			trackDur += d
		}
		if err := m.box("tkhd", &mp4.Tkhd{
			TrackID: sp.trackID, DurationV0: uint32(trackDur),
			Volume: audioVolume(sp.media), Matrix: identityMatrix(),
			Width: 0x00400000, Height: 0x00300000,
		}); err != nil {
			return err
		}
		return m.container("mdia", func() error {
			if err := m.box("mdhd", &mp4.Mdhd{
				Timescale: sp.timescale, DurationV0: uint32(trackDur),
				Language: [3]byte{'u' - 0x60, 'n' - 0x60, 'd' - 0x60}, // "und"
			}); err != nil {
				return err
			}
			if err := m.box("hdlr", &mp4.Hdlr{
				HandlerType: [4]byte(mp4.StrToBoxType(sp.media)),
				Name:        sp.media + " handler\x00",
			}); err != nil {
				return err
			}
			return m.container("minf", func() error {
				if sp.media == "vide" {
					if err := m.box("vmhd", &mp4.Vmhd{}); err != nil {
						return err
					}
				} else {
					if err := m.box("smhd", &mp4.Smhd{}); err != nil {
						return err
					}
				}
				if err := m.container("dinf", func() error {
					return m.container("dref", func() error {
						url := &mp4.Url{}
						url.SetFlags(mp4.UrlSelfContained)
						return m.box("url ", url)
					})
				}); err != nil {
					return err
				}
				return m.container("stbl", func() error {
					return writeStbl(m, sp, offsets, honest)
				})
			})
		})
	})
}

func audioVolume(media string) int16 {
	if media == "soun" {
		return 0x0100
	}
	return 0
}

func writeStbl(m *movWriter, sp spec, offsets []int64, honest bool) error {
	if err := writeStsd(m, sp); err != nil {
		return err
	}
	// stts
	stts := &mp4.Stts{EntryCount: 1, Entries: []mp4.SttsEntry{
		{SampleCount: uint32(len(sp.dur)), SampleDelta: uint32(sp.dur[0])},
	}}
	if err := m.box("stts", stts); err != nil {
		return err
	}
	// ctts v1 to preserve negative composition offsets
	ctts := &mp4.Ctts{}
	ctts.SetVersion(1)
	ctts.EntryCount = uint32(len(sp.ctts))
	for _, o := range sp.ctts {
		ctts.Entries = append(ctts.Entries, mp4.CttsEntry{SampleCount: 1, SampleOffsetV1: int32(o)})
	}
	if err := m.box("ctts", ctts); err != nil {
		return err
	}
	if sp.media == "vide" {
		var nums []uint32
		for i, s := range sp.sync {
			if s {
				nums = append(nums, uint32(i+1))
			}
		}
		if err := m.box("stss", &mp4.Stss{EntryCount: uint32(len(nums)), SampleNumber: nums}); err != nil {
			return err
		}
	}
	// stsc: one sample per chunk so stsc/stco/co64 all have one entry per
	// sample, matching the per-sample remux validation model.
	if err := m.box("stsc", &mp4.Stsc{EntryCount: 1, Entries: []mp4.StscEntry{
		{FirstChunk: 1, SamplesPerChunk: 1, SampleDescriptionIndex: 1},
	}}); err != nil {
		return err
	}
	// stsz
	sizes := make([]uint32, len(sp.payloads))
	for i, p := range sp.payloads {
		sizes[i] = uint32(len(p))
	}
	if err := m.box("stsz", &mp4.Stsz{SampleCount: uint32(len(sizes)), EntrySize: sizes}); err != nil {
		return err
	}
	// co64 (64-bit chunk offset box)
	co := make([]uint64, len(offsets))
	for i, o := range offsets {
		co[i] = uint64(o)
		if !honest && i == 0 {
			co[i] = uint64(1) << 40 // deliberately outside mdat
		}
	}
	return m.box("co64", &mp4.Co64{EntryCount: uint32(len(co)), ChunkOffset: co})
}

func writeStsd(m *movWriter, sp spec) error {
	if err := m.start("stsd"); err != nil {
		return err
	}
	// full-box header: version=0 flags=0, entry_count=1
	if err := m.raw([]byte{0, 0, 0, 0, 0, 0, 0, 1}); err != nil {
		return err
	}
	switch sp.media {
	case "vide":
		if err := m.start(sp.codec); err != nil {
			return err
		}
		vse := &mp4.VisualSampleEntry{
			Width: 64, Height: 48, Horizresolution: 0x00480000,
			Vertresolution: 0x00480000, FrameCount: 1, Depth: 0x0018,
		}
		vse.SetType(mp4.StrToBoxType(sp.codec))
		if err := m.leaf(vse); err != nil {
			return err
		}
		// minimal avcC: deterministic 7-byte config
		if err := m.start("avcC"); err != nil {
			return err
		}
		if err := m.raw([]byte{1, 0x4D, 0x40, 0x1E, 0xFF, 0xE1, 0}); err != nil {
			return err
		}
		if err := m.end(); err != nil { // avcC
			return err
		}
		if err := m.end(); err != nil { // codec entry
			return err
		}
	default:
		if err := m.start(sp.codec); err != nil {
			return err
		}
		ase := &mp4.AudioSampleEntry{
			ChannelCount: 2, SampleSize: 16, SampleRate: 48000 << 16,
		}
		ase.SetType(mp4.StrToBoxType(sp.codec))
		if err := m.leaf(ase); err != nil {
			return err
		}
		if err := m.start("esds"); err != nil {
			return err
		}
		if err := m.raw([]byte{0, 0, 0, 0, 3, 0x19, 0, 0, 0, 4, 0x11, 0x40, 0x15, 0, 0, 0, 0}); err != nil {
			return err
		}
		if err := m.end(); err != nil { // esds
			return err
		}
		if err := m.end(); err != nil { // codec entry
			return err
		}
	}
	return m.end() // stsd
}

// truncateLastBox produces a file whose final top-level box has an intact
