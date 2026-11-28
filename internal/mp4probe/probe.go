// Package mp4probe reads track structure from an MP4 container using go-mp4's
// box walker. It deliberately does not decode media: it reports durations,
// timescales and the sample tables mediasync needs to cross-check the raw
// bitstream against the manifest and to prove go-mp4 is wired into the build.
package mp4probe

import (
	"fmt"
	"io"

	mp4 "github.com/abema/go-mp4"

	"mediasync/internal/fault"
	"mediasync/internal/timeline"
)

// MaxBoxes bounds the box walk.
const MaxBoxes = 1 << 16

// Track is the container-side view of one MP4 track.
type Track struct {
	ID        uint32             `json:"id"`
	Kind      timeline.TrackKind `json:"kind"`
	Timescale timeline.Rational  `json:"timescale"`
	Duration  int64              `json:"duration_ticks"`
	Samples   int                `json:"samples"`
	// SyncSamples are 1-based sample numbers marked as sync samples by stss.
	SyncSamples []uint32 `json:"sync_samples,omitempty"`
}

// Struct is the parsed container overview.
type Struct struct {
	MajorBrand string  `json:"major_brand"`
	Timescale  int64   `json:"movie_timescale"`
	Tracks     []Track `json:"tracks"`
	Boxes      int     `json:"boxes"`
}

// Probe walks the top-level boxes and each trak's mdia/stbl, returning the
// container structure. A truncated or unreadable container is reported as a
// fault rather than panicking inside the box walker.
func Probe(r io.ReadSeeker) (Struct, fault.Report) {
	rep := fault.Report{Stage: "mp4"}
	var st Struct
	count := 0
	fileSize, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		rep.Add(fault.Fault{Kind: fault.KindIncompleteHeader, Detail: "container size: " + err.Error()})
		return st, rep
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		rep.Add(fault.Fault{Kind: fault.KindIncompleteHeader, Detail: "container seek: " + err.Error()})
		return st, rep
	}
	handler := func(h *mp4.ReadHandle) (interface{}, error) {
		count++
		if count > MaxBoxes {
			return nil, fmt.Errorf("box count exceeds %d", MaxBoxes)
		}
		// go-mp4 walks a header even when the declared box runs past EOF, so
		// verify each extent against the real file length here.
		if !h.BoxInfo.ExtendToEOF && h.BoxInfo.Offset+h.BoxInfo.Size > uint64(fileSize) {
			rep.Add(fault.Fault{Kind: fault.KindTruncatedSegment,
				Bytes: &fault.ByteRange{Start: int64(h.BoxInfo.Offset), End: fileSize},
				Detail: fmt.Sprintf("box %q declares %d bytes at offset %d, file ends at %d",
					h.BoxInfo.Type.String(), h.BoxInfo.Size, h.BoxInfo.Offset, fileSize)})
			// Skip this box: its payload is not present.
			return nil, nil
		}
		switch h.BoxInfo.Type {
		case mp4.BoxTypeFtyp():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if ftyp, ok := box.(*mp4.Ftyp); ok {
				st.MajorBrand = string(ftyp.MajorBrand[:])
			}
		case mp4.BoxTypeMvhd():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if mvhd, ok := box.(*mp4.Mvhd); ok {
				st.Timescale = int64(mvhd.Timescale)
			}
		case mp4.BoxTypeTrak(), mp4.BoxTypeMoov(), mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl():
			_, err := h.Expand()
			return nil, err
		case mp4.BoxTypeTkhd():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if tkhd, ok := box.(*mp4.Tkhd); ok {
				st.Tracks = append(st.Tracks, Track{ID: tkhd.TrackID, Duration: int64(tkhd.GetDuration())})
			}
		case mp4.BoxTypeHdlr():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if hdlr, ok := box.(*mp4.Hdlr); ok && len(st.Tracks) > 0 {
				t := &st.Tracks[len(st.Tracks)-1]
				t.Kind = handlerKind(string(hdlr.HandlerType[:]))
			}
		case mp4.BoxTypeMdhd():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if mdhd, ok := box.(*mp4.Mdhd); ok && len(st.Tracks) > 0 {
				t := &st.Tracks[len(st.Tracks)-1]
				ts, err := timeline.NewRational(int64(mdhd.Timescale), 1)
				if err == nil {
					t.Timescale = ts
				}
				t.Duration = int64(mdhd.GetDuration())
			}
		case mp4.BoxTypeStsz():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if stsz, ok := box.(*mp4.Stsz); ok && len(st.Tracks) > 0 {
				st.Tracks[len(st.Tracks)-1].Samples = int(stsz.SampleCount)
			}
		case mp4.BoxTypeStss():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if stss, ok := box.(*mp4.Stss); ok && len(st.Tracks) > 0 {
				st.Tracks[len(st.Tracks)-1].SyncSamples = append([]uint32(nil), stss.SampleNumber...)
			}
		}
		return nil, nil
	}
	if _, err := mp4.ReadBoxStructure(r, handler); err != nil {
		rep.Add(fault.Fault{Kind: fault.KindIncompleteHeader, Detail: "container walk: " + err.Error()})
		return st, rep
	}
	st.Boxes = count
	return st, rep
}

func handlerKind(h string) timeline.TrackKind {
	switch h {
	case "vide":
		return timeline.KindVideo
	case "soun":
		return timeline.KindAudio
	case "subt", "sbtl", "text":
		return timeline.KindSubtitle
	}
	return ""
}
