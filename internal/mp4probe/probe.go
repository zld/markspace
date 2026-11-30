// Package mp4probe reads the timing and sample tables of a published MP4
// fragment with go-mp4. It never decodes media: it reports what the
// container declares so those claims can be compared with decoded evidence.
package mp4probe

import (
	"fmt"
	"io"
	"os"

	mp4 "github.com/abema/go-mp4"
)

// Track is one track's container-level timing facts.
type Track struct {
	ID              uint32
	Handler         string // "vide", "soun", ...
	Timescale       uint32
	Duration        uint64 // in Timescale units (mdhd)
	MediaTime       int64  // first elst media time; -1 when absent
	SampleCount     uint32
	SampleDelta     uint32 // first stts delta in Timescale units
	SegmentDuration uint64 // sum of stts sample durations
	Width           uint16
	Height          uint16
	HasStts         bool
}

// DurationNS returns the declared duration on the shared time base.
func (t Track) DurationNS() (int64, error) { return rescaleU(t.Duration, t.Timescale) }

// SegmentDurationNS returns the stts-derived duration on the shared time base.
func (t Track) SegmentDurationNS() (int64, error) { return rescaleU(t.SegmentDuration, t.Timescale) }

// FrameDurationNS returns the first stts delta on the shared time base.
func (t Track) FrameDurationNS() (int64, error) {
	return rescaleU(uint64(t.SampleDelta), t.Timescale)
}

func rescaleU(v uint64, ts uint32) (int64, error) {
	if ts == 0 {
		return 0, fmt.Errorf("mp4probe: zero timescale")
	}
	if v > 1<<62/1_000_000_000 {
		return 0, fmt.Errorf("mp4probe: value %d too large", v)
	}
	return int64(v) * 1_000_000_000 / int64(ts), nil
}

// File is the probed content of one MP4 fragment.
type File struct {
	Path           string
	MovieTimescale uint32
	MovieDuration  uint64
	Tracks         []Track
	MdatOffset     uint64
	MdatSize       uint64
	BoxCount       int
}

// Probe opens path and extracts container timing facts.
func Probe(path string) (*File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ProbeReader(f, path)
}

// ProbeReader is Probe over an arbitrary seekable reader.
func ProbeReader(r io.ReadSeeker, name string) (*File, error) {
	out := &File{Path: name}
	count := 0
	// Count boxes in document order without expanding payloads beyond the
	// container hierarchy needed for traversal.
	_, err := mp4.ReadBoxStructure(r, func(h *mp4.ReadHandle) (interface{}, error) {
		count++
		if expands(h.BoxInfo.Type) {
			_, err := h.Expand()
			return nil, err
		}
		return nil, nil
	})
	if err != nil {
		return nil, fmt.Errorf("mp4probe: walk %s: %w", name, err)
	}
	out.BoxCount = count

	if bis, err := mp4.ExtractBoxWithPayload(r, nil, mp4.BoxPath{mp4.BoxTypeMoov(), mp4.BoxTypeMvhd()}); err == nil && len(bis) > 0 {
		if m, ok := bis[0].Payload.(*mp4.Mvhd); ok {
			out.MovieTimescale = m.Timescale
			out.MovieDuration = m.GetDuration()
		}
	}
	if bis, err := mp4.ExtractBox(r, nil, mp4.BoxPath{mp4.BoxTypeMdat()}); err == nil && len(bis) > 0 {
		out.MdatOffset = bis[0].Offset
		out.MdatSize = bis[0].Size
	}

	trakPaths, err := mp4.ExtractBox(r, nil, mp4.BoxPath{mp4.BoxTypeMoov(), mp4.BoxTypeTrak()})
	if err != nil {
		if err == mp4.ErrBoxInfoNotFound {
			return out, nil
		}
		return nil, fmt.Errorf("mp4probe: trak %s: %w", name, err)
	}
	for _, trak := range trakPaths {
		t := Track{MediaTime: -1}
		if bi, err := one(r, trak, mp4.BoxPath{mp4.BoxTypeTkhd()}); err == nil {
			if tk, ok := bi.Payload.(*mp4.Tkhd); ok {
				t.ID = tk.TrackID
				t.Width = uint16(tk.Width >> 16)
				t.Height = uint16(tk.Height >> 16)
			}
		}
		if bi, err := one(r, trak, mp4.BoxPath{mp4.BoxTypeMdia(), mp4.BoxTypeMdhd()}); err == nil {
			if m, ok := bi.Payload.(*mp4.Mdhd); ok {
				t.Timescale = m.Timescale
				t.Duration = m.GetDuration()
			}
		}
		if bi, err := one(r, trak, mp4.BoxPath{mp4.BoxTypeMdia(), mp4.BoxTypeHdlr()}); err == nil {
			if hd, ok := bi.Payload.(*mp4.Hdlr); ok {
				t.Handler = string(hd.HandlerType[:])
			}
		}
		if bi, err := one(r, trak, mp4.BoxPath{mp4.BoxTypeEdts(), mp4.BoxTypeElst()}); err == nil {
			if e, ok := bi.Payload.(*mp4.Elst); ok && len(e.Entries) > 0 {
				t.MediaTime = e.GetMediaTime(0)
			}
		}
		stbl := mp4.BoxPath{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl()}
		if bi, err := one(r, trak, append(stbl, mp4.BoxTypeStsz())); err == nil {
			if s, ok := bi.Payload.(*mp4.Stsz); ok {
				t.SampleCount = s.SampleCount
			}
		}
		if bi, err := one(r, trak, append(stbl, mp4.BoxTypeStts())); err == nil {
			if s, ok := bi.Payload.(*mp4.Stts); ok && len(s.Entries) > 0 {
				t.HasStts = true
				t.SampleDelta = s.Entries[0].SampleDelta
				var sum uint64
				var cnt uint32
				for _, e := range s.Entries {
					sum += uint64(e.SampleCount) * uint64(e.SampleDelta)
					cnt += e.SampleCount
				}
				t.SegmentDuration = sum
				if t.SampleCount == 0 {
					t.SampleCount = cnt
				}
			}
		}
		out.Tracks = append(out.Tracks, t)
	}
	return out, nil
}

func one(r io.ReadSeeker, parent *mp4.BoxInfo, path mp4.BoxPath) (*mp4.BoxInfoWithPayload, error) {
	bis, err := mp4.ExtractBoxWithPayload(r, parent, path)
	if err != nil {
		return nil, err
	}
	if len(bis) == 0 {
		return nil, mp4.ErrBoxInfoNotFound
	}
	return bis[0], nil
}

func expands(t mp4.BoxType) bool {
	switch t {
	case mp4.BoxTypeMoov(), mp4.BoxTypeTrak(), mp4.BoxTypeMdia(),
		mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeEdts(),
		mp4.BoxTypeDinf(), mp4.BoxTypeMvex():
		return true
	}
	return false
}

// VideoTrack returns the first video track, if any.
func (f *File) VideoTrack() (Track, bool) {
	for _, t := range f.Tracks {
		if t.Handler == "vide" {
			return t, true
		}
	}
	return Track{}, false
}

// AudioTrack returns the first audio track, if any.
func (f *File) AudioTrack() (Track, bool) {
	for _, t := range f.Tracks {
		if t.Handler == "soun" {
			return t, true
		}
	}
	return Track{}, false
}
