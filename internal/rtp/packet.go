package ing

import (
	"github.com/pion/rtp"

	"regress/internal"
)

// PacketFromRecord parses one RTP record payload. Invalid RTP (bad version,
// short header, broken padding) is a stable CodePacketInvalid error carrying
// the record's input offset.
func PacketFromRecord(seq uint32, payload []byte, offset int64) (Packet, error) {
	var rp rtp.Packet
	if err := rp.Unmarshal(payload); err != nil {
		return Packet{}, core.Wrap(core.CodePacketInvalid, core.PhaseRecord, err,
			"RTP record %d is invalid", seq).WithOffset(offset)
	}
	if rp.Version != 2 {
		return Packet{}, core.NewError(core.CodePacketInvalid, core.PhaseRecord,
			"RTP record %d has version %d, want 2", seq, rp.Version).WithOffset(offset)
	}
	data := make([]byte, len(rp.Payload))
	copy(data, rp.Payload)
	return Packet{
		SSRC:    rp.SSRC,
		Seq:     rp.SequenceNumber,
		RTPTS:   rp.Timestamp,
		Marker:  rp.Marker,
		Offset:  offset,
		Payload: data,
	}, nil
}

// PrimarySSRC returns the SSRC with the most received packets, or 0 for an
// empty stream. Ties break toward the lowest SSRC so results are stable.
func PrimarySSRC(stats []TrackStats) uint32 {
	var best TrackStats
	found := false
	for _, s := range stats {
		if !found || s.Received > best.Received || (s.Received == best.Received && s.SSRC < best.SSRC) {
			best, found = s, true
		}
	}
	if !found {
		return 0
	}
	return best.SSRC
}
