package fragment

import (
	"bytes"

	"avcheck/internal/fault"
	"github.com/abema/go-mp4"
)

// The parser keeps its own offset-tracking walk so that faults can name the
// exact input byte, and uses go-mp4 to decode the structured payloads. This
// gives one authoritative box reader/writer shared with the fixture writer
// while preserving per-field diagnostics.

// decodeBox decodes a complete box (including its header) with go-mp4.
func decodeBox(data []byte, h boxHeader, dst mp4.IBox) error {
	if h.end > int64(len(data)) || h.offset < 0 || h.end < h.offset {
		return fault.New(fault.StageParse, fault.ReasonLengthOverflow, h.offset,
			"box %s range [%d,%d) is outside the input", h.typ, h.offset, h.end)
	}
	raw := data[h.offset:h.end]
	bi, err := mp4.ReadBoxInfo(bytes.NewReader(raw))
	if err != nil {
		return fault.Wrap(fault.StageParse, fault.ReasonTruncatedBox, h.offset, err)
	}
	if bi.Type.String() != h.typ || bi.Size != uint64(len(raw)) {
		return fault.New(fault.StageParse, fault.ReasonTruncatedBox, h.offset,
			"box header disagrees with the parser at byte %d", h.offset)
	}
	payload := raw[bi.HeaderSize:]
	ctx := mp4.Context{}
	if _, err := mp4.Unmarshal(bytes.NewReader(payload), uint64(len(payload)), dst, ctx); err != nil {
		return fault.Wrap(fault.StageParse, fault.ReasonUnsupportedBox, h.offset, err)
	}
	return nil
}

// decodeMfhd returns the sequence number decoded by go-mp4.
func decodeMfhd(data []byte, h boxHeader) (uint32, error) {
	box := &mp4.Mfhd{}
	if err := decodeBox(data, h, box); err != nil {
		return 0, err
	}
	return box.SequenceNumber, nil
}

// decodeTfdt returns the base media decode time decoded by go-mp4.
func decodeTfdt(data []byte, h boxHeader) (uint64, error) {
	box := &mp4.Tfdt{}
	if err := decodeBox(data, h, box); err != nil {
		return 0, err
	}
	return box.GetBaseMediaDecodeTime(), nil
}

// decodeTfhd returns the track id and sample defaults decoded by go-mp4.
func decodeTfhd(data []byte, h boxHeader) (uint32, uint32, uint32, uint32, error) {
	box := &mp4.Tfhd{}
	if err := decodeBox(data, h, box); err != nil {
		return 0, 0, 0, 0, err
	}
	return box.TrackID, box.DefaultSampleDuration, box.DefaultSampleSize, box.DefaultSampleFlags, nil
}

// decodeTrun returns the sample count and data offset decoded by go-mp4.
func decodeTrun(data []byte, h boxHeader) (uint32, int32, int, error) {
	box := &mp4.Trun{}
	if err := decodeBox(data, h, box); err != nil {
		return 0, 0, 0, err
	}
	return box.SampleCount, box.DataOffset, len(box.Entries), nil
}
