package internal

import (
	"fmt"

	"github.com/abema/go-mp4"
)

// parseInitFields extracts timescale (preferring mdhd, the authoritative
// track-level clock; mvhd is the fallback) and the trex track id.
func parseInitFields(file string, data []byte) (*InitMeta, error) {
	init := &InitMeta{}
	var mvhdScale uint32
	err := extract(data, func(info mp4.BoxInfo, box mp4.IBox) {
		switch b := box.(type) {
		case *mp4.Mvhd:
			mvhdScale = b.Timescale
		case *mp4.Mdhd:
			if b.Timescale != 0 {
				init.Timescale = b.Timescale
			}
		case *mp4.Trex:
			init.TrackID = b.TrackID
		}
	})
	if err != nil {
		return nil, NewTraceError(ErrUnsupported, err.Error(), WithFile(file))
	}
	if init.Timescale == 0 {
		init.Timescale = mvhdScale
	}
	if init.Timescale == 0 {
		return nil, NewTraceError(ErrMissingBox, "no usable timescale in moov",
			WithFile(file))
	}
	return init, nil
}

// parseMediaFields combines the trusted boundary scan with go-mp4 field
// extraction for mfhd/tfhd/tfdt and validates the required moof+mdat pair.
func parseMediaFields(file string, data []byte, boxes []BoxHeader, moof BoxHeader) (*SegmentMeta, error) {
	mdat, ok := findBox(boxes, "mdat")
	if !ok {
		return nil, NewTraceError(ErrMissingBox, "media segment has moof but no mdat",
			WithFile(file), WithOffset(moof.Offset),
			WithInterval(Interval{From: moof.Offset, To: moof.End()}))
	}
	seg := &SegmentMeta{
		Moof: moof,
		Mdat: mdat,
		MdatPayload: Interval{
			From: mdat.PayloadOffset(),
			To:   mdat.End(),
		},
	}
	seenMfhd, seenTfhd := false, false
	err := extract(data, func(info mp4.BoxInfo, box mp4.IBox) {
		switch b := box.(type) {
		case *mp4.Mfhd:
			seenMfhd = true
			seg.Sequence = b.SequenceNumber
		case *mp4.Tfhd:
			seenTfhd = true
			seg.TrackID = b.TrackID
		case *mp4.Tfdt:
			seg.HasTfdt = true
			seg.TfdtRaw = b.GetBaseMediaDecodeTime()
			seg.TfdtBytes = tfdtByteWidth(b)
		}
	})
	if err != nil {
		return nil, NewTraceError(ErrUnsupported, err.Error(), WithFile(file),
			WithOffset(moof.Offset))
	}
	if !seenMfhd {
		return nil, NewTraceError(ErrMissingBox, "mfhd box absent in moof",
			WithFile(file), WithOffset(moof.Offset))
	}
	if !seenTfhd {
		return nil, NewTraceError(ErrMissingBox, "tfhd box absent in traf",
			WithFile(file), WithOffset(moof.Offset))
	}
	if !seg.HasTfdt {
		return nil, NewTraceError(ErrMissingBox, "tfdt box absent in traf",
			WithFile(file), WithOffset(moof.Offset))
	}
	if seg.TfdtBytes == 0 {
		return nil, NewTraceError(ErrUnsupported,
			fmt.Sprintf("unsupported tfdt version"), WithFile(file))
	}
	return seg, nil
}

// tfdtByteWidth reports the storage width of baseMediaDecodeTime: 4 bytes for
// tfdt version 0, 8 bytes for version 1. This is the value exposed as
// precision_bytes in the demo summary.
func tfdtByteWidth(t *mp4.Tfdt) int {
	if t.GetVersion() == 1 {
		return 8
	}
	if t.GetVersion() == 0 {
		return 4
	}
	return 0
}
