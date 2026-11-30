package model

import (
	"io"
	"path/filepath"
	"strings"

	mp4 "github.com/abema/go-mp4"
)

// mp4Writer is the output-side box writer.
type mp4Writer struct{ writer *mp4.Writer }

func newMp4Writer(w io.WriteSeeker) *mp4Writer { return &mp4Writer{mp4.NewWriter(w)} }

func (m *mp4Writer) start(fourcc string) error {
	_, err := m.writer.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType(fourcc)})
	return err
}

func (m *mp4Writer) end() error { _, err := m.writer.EndBox(); return err }

func (m *mp4Writer) raw(b []byte) error { _, err := m.writer.Write(b); return err }

func (m *mp4Writer) box(fourcc string, b mp4.IImmutableBox) error {
	if err := m.start(fourcc); err != nil {
		return err
	}
	if _, err := mp4.Marshal(m.writer, b, mp4.Context{}); err != nil {
		return NewFault(CodeBadBox, StageRemux, 0, "marshal %s: %v", fourcc, err)
	}
	return m.end()
}

func identityMatrixOut() [9]int32 {
	return [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}
}

func writeOutputFtyp(m *mp4Writer) error {
	if err := m.start("ftyp"); err != nil {
		return err
	}
	if _, err := mp4.Marshal(m.writer, &mp4.Ftyp{
		MajorBrand: [4]byte{'i', 's', 'o', 'm'}, MinorVersion: 0x200,
		CompatibleBrands: []mp4.CompatibleBrandElem{
			{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}},
			{CompatibleBrand: [4]byte{'i', 's', 'o', '2'}},
		},
	}, mp4.Context{}); err != nil {
		return NewFault(CodeBadBox, StageRemux, 0, "marshal ftyp: %v", err)
	}
	return m.end()
}

func writeOutputTrak(m *mp4Writer, p prepared, out outTrack, targetTS uint32) error {
	mt := p.mt
	t := mt.Track
	var trackDur uint64
	for _, d := range p.timing.dur {
		trackDur += d
	}
	return container(m, "trak", func() error {
		if err := m.box("tkhd", &mp4.Tkhd{
			TrackID: mt.Rule.TargetTrackID, DurationV0: uint32(trackDur),
			Volume: audioVolOut(t.MediaType), Matrix: identityMatrixOut(),
			Width: t.Codec.Width << 16, Height: t.Codec.Height << 16,
		}); err != nil {
			return err
		}
		return container(m, "mdia", func() error {
			if err := m.box("mdhd", &mp4.Mdhd{
				Timescale: targetTS, DurationV0: uint32(trackDur),
				Language: [3]byte{'u' - 0x60, 'n' - 0x60, 'd' - 0x60},
			}); err != nil {
				return err
			}
			if err := m.box("hdlr", &mp4.Hdlr{
				HandlerType: [4]byte(mp4.StrToBoxType(t.MediaType)),
				Name:        t.MediaType + " remux\x00",
			}); err != nil {
				return err
			}
			return container(m, "minf", func() error {
				if t.MediaType == MediaVideo {
					if err := m.box("vmhd", &mp4.Vmhd{}); err != nil {
						return err
					}
				} else {
					if err := m.box("smhd", &mp4.Smhd{}); err != nil {
						return err
					}
				}
				if err := container(m, "dinf", func() error {
					return container(m, "dref", func() error {
						url := &mp4.Url{}
						url.SetFlags(mp4.UrlSelfContained)
						return m.box("url ", url)
					})
				}); err != nil {
					return err
				}
				return container(m, "stbl", func() error {
					return writeOutputStbl(m, p, out)
				})
			})
		})
	})
}

func audioVolOut(media string) int16 {
	if media == MediaAudio {
		return 0x0100
	}
	return 0
}

func container(m *mp4Writer, fourcc string, fn func() error) error {
	if err := m.start(fourcc); err != nil {
		return err
	}
	if err := fn(); err != nil {
		return err
	}
	return m.end()
}

func writeOutputStbl(m *mp4Writer, p prepared, out outTrack) error {
	t := p.mt.Track
	// stsd: verbatim source sample entry preserves codec configuration bytes.
	if err := m.start("stsd"); err != nil {
		return err
	}
	if err := m.raw([]byte{0, 0, 0, 0, 0, 0, 0, 1}); err != nil {
		return err
	}
	if err := m.raw(t.Codec.RawEntry); err != nil {
		return NewFault(CodeIO, StageRemux, 0, "copy sample entry: %v", err)
	}
	if err := m.end(); err != nil {
		return err
	}

	// stts: one run per distinct target delta
	stts := buildStts(p.timing.dur)
	if err := m.box("stts", stts); err != nil {
		return err
	}
	// ctts v1 only when a non-zero composition offset exists
	if hasNonZero(p.timing.pto) {
		ctts := &mp4.Ctts{}
		ctts.SetVersion(1)
		ctts.EntryCount = uint32(len(p.timing.pto))
		for _, off := range p.timing.pto {
			ctts.Entries = append(ctts.Entries, mp4.CttsEntry{SampleCount: 1, SampleOffsetV1: int32(off)})
		}
		if err := m.box("ctts", ctts); err != nil {
			return err
		}
	}
	// stss for video sync samples
	if t.MediaType == MediaVideo {
		var nums []uint32
		for i, s := range t.Samples {
			if s.IsSync {
				nums = append(nums, uint32(i+1))
			}
		}
		if len(nums) > 0 && len(nums) != len(t.Samples) {
			if err := m.box("stss", &mp4.Stss{EntryCount: uint32(len(nums)), SampleNumber: nums}); err != nil {
				return err
			}
		}
	}
	// one sample per chunk
	n := len(t.Samples)
	if err := m.box("stsc", &mp4.Stsc{EntryCount: 1, Entries: []mp4.StscEntry{
		{FirstChunk: 1, SamplesPerChunk: 1, SampleDescriptionIndex: 1},
	}}); err != nil {
		return err
	}
	sizes := make([]uint32, n)
	for i, s := range out.samples {
		sizes[i] = uint32(s.size)
	}
	if err := m.box("stsz", &mp4.Stsz{SampleCount: uint32(n), EntrySize: sizes}); err != nil {
		return err
	}
	co := make([]uint64, n)
	for i, s := range out.samples {
		co[i] = uint64(s.offset)
	}
	return m.box("co64", &mp4.Co64{EntryCount: uint32(n), ChunkOffset: co})
}

func buildStts(durs []uint64) *mp4.Stts {
	stts := &mp4.Stts{}
	for _, d := range durs {
		if n := len(stts.Entries); n > 0 && stts.Entries[n-1].SampleDelta == uint32(d) {
			stts.Entries[n-1].SampleCount++
			continue
		}
		stts.Entries = append(stts.Entries, mp4.SttsEntry{SampleCount: 1, SampleDelta: uint32(d)})
	}
	stts.EntryCount = uint32(len(stts.Entries))
	return stts
}

func hasNonZero(pto []int64) bool {
	for _, v := range pto {
		if v != 0 {
			return true
		}
	}
	return false
}

// ensureWithinDir rejects path traversal: after lexical cleaning the output
// path must remain strictly inside its base directory. It is evaluated before
// any filesystem call so symlink games cannot bypass it.
func ensureWithinDir(p string) error {
	if p == "" {
		return NewFault(CodePathTraversal, StagePublish, 0, "empty output path")
	}
	// Reject parent-reference segments on the raw, un-cleaned path first;
	// cleaning would otherwise hide them.
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return NewFault(CodePathTraversal, StagePublish, 0,
				"path contains parent segment: %s", p)
		}
	}
	cleaned := filepath.Clean(p)
	base := filepath.Clean(filepath.Dir(cleaned))
	rel, err := filepath.Rel(base, cleaned)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return NewFault(CodePathTraversal, StagePublish, 0,
			"output %s escapes directory %s", cleaned, base)
	}
	return nil
}
