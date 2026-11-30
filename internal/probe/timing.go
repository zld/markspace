package probe

import (
	"bytes"
	"fmt"

	mp4 "github.com/abema/go-mp4"

	"continuity/internal/fault"
)

// unmarshalTiming decodes a CMAF timing box at the current reader position
// using go-mp4's schema definitions. The reader must be positioned at the
// box payload; on return traversal re-seeks to the next sibling itself.
func unmarshalTiming(r *bytes.Reader, h *boxHeader, s *SampleInfo, file string) error {
	payloadSize := h.size - h.headerSize
	switch h.typ {
	case "mdhd":
		var box mp4.Mdhd
		if _, err := mp4.Unmarshal(r, payloadSize, &box, mp4.Context{}); err != nil {
			return fault.New(fault.KindInvalidBox, file, int64(h.pos), "probe",
				fmt.Errorf("mdhd: %w", err))
		}
		s.Timescale = box.Timescale
	case "mfhd":
		var box mp4.Mfhd
		if _, err := mp4.Unmarshal(r, payloadSize, &box, mp4.Context{}); err != nil {
			return fault.New(fault.KindInvalidBox, file, int64(h.pos), "probe",
				fmt.Errorf("mfhd: %w", err))
		}
		s.SequenceNumber = box.SequenceNumber
	case "tfhd":
		var box mp4.Tfhd
		if _, err := mp4.Unmarshal(r, payloadSize, &box, mp4.Context{}); err != nil {
			return fault.New(fault.KindInvalidBox, file, int64(h.pos), "probe",
				fmt.Errorf("tfhd: %w", err))
		}
		s.TrackID = box.TrackID
	case "tfdt":
		var box mp4.Tfdt
		if _, err := mp4.Unmarshal(r, payloadSize, &box, mp4.Context{}); err != nil {
			return fault.New(fault.KindInvalidBox, file, int64(h.pos), "probe",
				fmt.Errorf("tfdt: %w", err))
		}
		s.BaseMediaTime = box.GetBaseMediaDecodeTime()
	case "trun":
		var box mp4.Trun
		if _, err := mp4.Unmarshal(r, payloadSize, &box, mp4.Context{}); err != nil {
			return fault.New(fault.KindInvalidBox, file, int64(h.pos), "probe",
				fmt.Errorf("trun: %w", err))
		}
		s.Count = int(box.SampleCount)
		if box.CheckFlag(0x000100) { // sample-duration-present
			s.Durations = make([]uint32, 0, len(box.Entries))
			for _, e := range box.Entries {
				s.Durations = append(s.Durations, e.SampleDuration)
			}
		}
	}
	return nil
}
