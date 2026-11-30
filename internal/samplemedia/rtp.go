package samplemedia

import (
	"encoding/binary"

	"github.com/pion/rtp"
)

// Payload types used inside the synthetic relay streams.
const (
	PTMedia      = 96 // ordinary track media packets
	PTTransition = 97 // transition descriptor packets
)

// TransitionMagic prefixes every transition packet payload so the parser can
// tell transition descriptors apart from ordinary media.
var TransitionMagic = [4]byte{'T', 'R', 'N', 'S'}

// TrackStream is one synthesized RTP track: an SSRC, its clock rate and the
// ordered packet list. Transition packets are emitted on the destination
// track's SSRC but keep PTTransition and name both source tracks.
type TrackStream struct {
	TrackID  uint16
	SSRC     uint32
	Rate     uint32
	Packets  []*rtp.Packet
	ClipTick []uint32 // start tick of each clip, in order
}

// RTPScenario describes the multi-track timeline to synthesize.
type RTPScenario struct {
	Seed             uint64
	Tracks           int
	ClipsPerTrack    int
	PacketsPerClip   int
	ClipDurationTick uint32
	TransitionTick   uint32 // start tick of the single cross-track transition
	TransitionDur    uint32 // transition duration in ticks
}

// DefaultRTP returns the standard two-track scenario used by tests and demo.
func DefaultRTP(seed uint64) RTPScenario {
	return RTPScenario{
		Seed:             seed,
		Tracks:           2,
		ClipsPerTrack:    3,
		PacketsPerClip:   3,
		ClipDurationTick: 9000, // 100 ms at 90 kHz
		TransitionTick:   9000, // overlaps the start of clip 1
		TransitionDur:    1800, // 20 ms
	}
}

// BuildRTP renders every track stream deterministically.
func BuildRTP(sc RTPScenario) []*TrackStream {
	if sc.Tracks <= 0 {
		sc.Tracks = 2
	}
	if sc.ClipsPerTrack <= 0 {
		sc.ClipsPerTrack = 3
	}
	if sc.PacketsPerClip <= 0 {
		sc.PacketsPerClip = 3
	}
	if sc.ClipDurationTick == 0 {
		sc.ClipDurationTick = 9000
	}
	out := make([]*TrackStream, 0, sc.Tracks)
	var seq uint16
	for t := 0; t < sc.Tracks; t++ {
		tid := uint16(t + 1)
		ssrc := uint32(0xA000) + uint32(t)
		ts := &TrackStream{TrackID: tid, SSRC: ssrc, Rate: 90000}
		var clipStarts []uint32
		var ts32 uint32 = uint32(sc.Seed&0xFFFF) * 90
		for c := 0; c < sc.ClipsPerTrack; c++ {
			clipStarts = append(clipStarts, ts32)
			for p := 0; p < sc.PacketsPerClip; p++ {
				pl := make([]byte, 12)
				pl[0] = byte(tid)
				pl[1] = byte(c)
				copy(pl[2:], filler(sc.Seed+uint64(seq), 10))
				pkt := &rtp.Packet{
					Header: rtp.Header{
						Version:        2,
						PayloadType:    PTMedia,
						SSRC:           ssrc,
						SequenceNumber: seq,
						Timestamp:      ts32,
						Marker:         p == sc.PacketsPerClip-1,
					},
					Payload: pl,
				}
				seq++
				ts.Packets = append(ts.Packets, pkt)
			}
			ts32 += sc.ClipDurationTick
		}
		ts.ClipTick = clipStarts
		// Track 1 (the destination) additionally carries the transition
		// descriptor linking source track 0 into track 1.
		if t == 1 && sc.Tracks > 1 && sc.TransitionDur > 0 {
			start := uint32(sc.Seed&0xFFFF)*90 + sc.TransitionTick
			// Layout: magic(4) src(2) dst(2) start(4) duration(4) = 16 bytes.
			pl := make([]byte, 16)
			copy(pl[0:4], TransitionMagic[:])
			binary.BigEndian.PutUint16(pl[4:6], 1) // source track
			binary.BigEndian.PutUint16(pl[6:8], 2) // destination track
			binary.BigEndian.PutUint32(pl[8:12], start)
			binary.BigEndian.PutUint32(pl[12:16], sc.TransitionDur)
			ts.Packets = append(ts.Packets, &rtp.Packet{
				Header: rtp.Header{
					Version: 2, PayloadType: PTTransition, SSRC: ssrc,
					SequenceNumber: seq, Timestamp: start, Marker: true,
				},
				Payload: pl,
			})
			seq++
		}
		out = append(out, ts)
	}
	return out
}

// MarshalStream serializes every packet in order, prefixed with a 16-bit
// length field so frames can be reframed from a byte stream.
func MarshalStream(st *TrackStream) []byte {
	buf := make([]byte, 0, len(st.Packets)*32)
	for _, p := range st.Packets {
		raw, _ := p.Marshal()
		hdr := make([]byte, 2)
		binary.BigEndian.PutUint16(hdr, uint16(len(raw)))
		buf = append(buf, hdr...)
		buf = append(buf, raw...)
	}
	return buf
}
