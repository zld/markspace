package segment

import (
	"encoding/binary"

	"github.com/pion/rtp"

	"mediarepair/internal/model"
)

// RTPRefClockRate is the reference clock rate used for RTP capture tracks.
const RTPRefClockRate = 90000

// ParseRTPReference parses a capture of length-prefixed RTP packets
// ([2-byte big-endian length][packet]) into a 32-bit reference clock track.
// Wrap of the 32-bit RTP timestamp is handled downstream by the repair
// stage using the track modulus.
func ParseRTPReference(path, trackID string) (*TrackData, error) {
	data, err := readSegment(path)
	if err != nil {
		return nil, err
	}
	td := &TrackData{
		TrackID: trackID, Source: path,
		Base:    model.Timebase{Num: 1, Den: RTPRefClockRate},
		Modulus: 1 << 32,
	}
	off := 0
	for off < len(data) {
		if off+2 > len(data) {
			return nil, &model.Error{Stage: model.StageParse, File: path, Track: trackID,
				Offset: int64(off), Reason: "truncated RTP record length"}
		}
		n := int(binary.BigEndian.Uint16(data[off : off+2]))
		if n < 12 || off+2+n > len(data) {
			return nil, &model.Error{Stage: model.StageParse, File: path, Track: trackID,
				Offset: int64(off), Reason: "truncated RTP packet"}
		}
		var pkt rtp.Packet
		if err := pkt.Unmarshal(data[off+2 : off+2+n]); err != nil {
			return nil, &model.Error{Stage: model.StageParse, File: path, Track: trackID,
				Offset: int64(off), Reason: "invalid RTP packet", Err: err}
		}
		ts := model.Instant{Ticks: int64(pkt.Timestamp), Base: td.Base}
		td.Samples = append(td.Samples, Sample{
			DTS: ts, PTS: ts, Position: int64(off), Index: len(td.Samples),
		})
		off += 2 + n
	}
	if len(td.Samples) == 0 {
		return nil, &model.Error{Stage: model.StageParse, File: path, Track: trackID, Reason: "no RTP packets"}
	}
	return td, nil
}
