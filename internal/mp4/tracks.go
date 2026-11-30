package mp4

import (
	"os"

	gomp4 "github.com/abema/go-mp4"

	"rtpregress/internal/fault"
)

// Sample is one decoded sample-table entry with its raw file extent.
type Sample struct {
	Index  uint32
	Offset int64
	Size   uint32
	DTS    uint64 // decode timestamp in track timescale ticks
}

// Track is a parsed track: timescale plus the expanded sample table.
type Track struct {
	ID        uint32
	Timescale uint32
	Samples   []Sample
}

// ParseTracks reads the track sample tables of path and validates every
// sample offset/length against the file size.
func ParseTracks(path string) ([]Track, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fault.New(fault.CodeInternal, StageParse, path, -1, "stat: %v", err)
	}
	fileSize := st.Size()

	col := &collector{raw: map[uint32][]tableBox{}}
	var tracks []*Track
	cur := func() *Track {
		if len(tracks) == 0 {
			tracks = append(tracks, &Track{})
		}
		return tracks[len(tracks)-1]
	}
	err = Walk(path, func(b Box, h *gomp4.ReadHandle) error {
		switch b.Type {
		case "trak":
			tracks = append(tracks, &Track{})
		case "tkhd":
			box, _, err := h.ReadPayload()
			if err != nil {
				return readFault(path, b, err)
			}
			cur().ID = box.(*gomp4.Tkhd).TrackID
		case "mdhd":
			box, _, err := h.ReadPayload()
			if err != nil {
				return readFault(path, b, err)
			}
			cur().Timescale = box.(*gomp4.Mdhd).Timescale
		case "stts", "stsc", "stsz", "stco", "co64":
			box, _, err := h.ReadPayload()
			if err != nil {
				return readFault(path, b, err)
			}
			col.raw[cur().ID] = append(col.raw[cur().ID], tableBox{bType: b.Type, box: box})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	out := make([]Track, 0, len(tracks))
	for _, tr := range tracks {
		if tr.Timescale == 0 {
			return nil, fault.New(fault.CodeTimebase, StageParse, path, -1,
				"track %d has zero timescale", tr.ID).WithTrack(tr.ID)
		}
		samples, err := expandSamples(path, tr.ID, col.raw[tr.ID])
		if err != nil {
			return nil, err
		}
		for _, s := range samples {
			if s.Offset < 0 || s.Offset+int64(s.Size) > fileSize {
				return nil, fault.New(fault.CodeSampleBound, StageParse, path, s.Offset,
					"sample %d of track %d spans [%d,%d) beyond file size %d",
					s.Index, tr.ID, s.Offset, s.Offset+int64(s.Size), fileSize).
					WithRange(s.Offset, s.Offset+int64(s.Size)).WithTrack(tr.ID)
			}
		}
		out = append(out, Track{ID: tr.ID, Timescale: tr.Timescale, Samples: samples})
	}
	return out, nil
}

func readFault(path string, b Box, err error) error {
	return fault.New(fault.CodeTruncated, StageParse, path, b.Offset,
		"read %s payload: %v", b.Type, err)
}
