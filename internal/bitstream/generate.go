package bitstream

import (
	"fmt"
	"math/rand"

	"github.com/pion/rtp"

	"mediasync/internal/fault"
)

// BuildH264 generates a deterministic Annex B H.264 stream with the requested
// number of pictures. Every keyInterval-th picture is an IDR; the others are
// non-IDR slices referencing prior frames. Each picture is one slice NAL; a
// small SPS/PPS precede the first IDR and repeat at each keyframe, as a
// real muxer would emit. Payload bytes are derived from seed so runs are
// reproducible.
func BuildH264(seed int64, frames, keyInterval int) []byte {
	rng := rand.New(rand.NewSource(seed))
	var out []byte
	emit := func(u []byte) {
		out = append(out, 0, 0, 0, 1)
		out = append(out, u...)
	}
	for f := 0; f < frames; f++ {
		key := f%keyInterval == 0
		if key {
			emit(spsNAL())
			emit(ppsNAL())
			emit(h264Slice(true, rng))
		} else {
			emit(h264Slice(false, rng))
		}
	}
	return out
}

func spsNAL() []byte {
	b := []byte{0x67, 0x42, 0x00, 0x1f, 0xa5, 0x81, 0xe1, 0x40, 0x00}
	return b
}

func ppsNAL() []byte { return []byte{0x68, 0xce, 0x38, 0x80} }

// h264Slice writes a slice NAL whose first_mb_in_slice is zero so it starts a
// picture, followed by a deterministic payload. The use of RBSP trailing bits
// keeps the parse honest for the scanner.
func h264Slice(idr bool, rng *rand.Rand) []byte {
	header := byte(0x41)
	if idr {
		header = 0x65
	}
	w := &bitWriter{}
	w.ue(0) // first_mb_in_slice
	if idr {
		w.ue(7) // I slice
	} else {
		w.ue(5) // P slice
	}
	w.ue(0) // pic_parameter_set_id
	w.ue(0) // frame_num
	// Payload: seeded bytes that never contain a start code prefix.
	body := make([]byte, 12+rng.Intn(24))
	for i := range body {
		v := byte(rng.Intn(256))
		if v == 0 {
			v = 0x5a
		}
		body[i] = v
	}
	out := append([]byte{header}, w.bytes()...)
	out = append(out, body...)
	return append(out, 0x80) // rbsp_stop_one_bit + alignment
}

// BuildH265 generates a deterministic Annex B H.265 stream with IRAP pictures
// at every keyInterval.
func BuildH265(seed int64, frames, keyInterval int) []byte {
	rng := rand.New(rand.NewSource(seed))
	var out []byte
	emit := func(u []byte) {
		out = append(out, 0, 0, 0, 1)
		out = append(out, u...)
	}
	for f := 0; f < frames; f++ {
		key := f%keyInterval == 0
		if key {
			emit([]byte{0x40, 0x01, 0x0c, 0x01}) // VPS (type 32)
			emit([]byte{0x42, 0x01, 0x01, 0x01}) // SPS (type 33)
			emit([]byte{0x44, 0x01, 0xc0, 0x80}) // PPS (type 34)
			out = append(out, 0, 0, 0, 1)
			out = append(out, 0x26, 0x01, 0xaf) // IDR_W_RADL (type 19)
		} else {
			out = append(out, 0, 0, 1)
			out = append(out, 0x02, 0x01, 0xd0) // TRAIL_R (type 1)
		}
		n := 10 + rng.Intn(20)
		body := make([]byte, n)
		for i := range body {
			v := byte(rng.Intn(256))
			if v == 0 {
				v = 0x6b
			}
			body[i] = v
		}
		out = append(out, body...)
	}
	return out
}

// BuildAV1 generates a deterministic low-overhead AV1 OBU stream with a
// sequence header followed by shown key and inter frames.
func BuildAV1(seed int64, frames, keyInterval int) []byte {
	rng := rand.New(rand.NewSource(seed))
	var out []byte
	out = append(out, obu(OBUTemporalDelim, nil)...)
	out = append(out, obu(OBUSequenceHeader, av1SeqPayload())...)
	for f := 0; f < frames; f++ {
		key := f%keyInterval == 0
		out = append(out, obu(OBUFrame, av1FramePayload(key, rng))...)
	}
	return out
}

func obu(typ int, payload []byte) []byte {
	hdr := byte(typ)<<3 | 0x02 // size field present
	out := []byte{hdr}
	n := len(payload)
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n > 0 {
			out = append(out, b|0x80)
		} else {
			out = append(out, b)
			break
		}
	}
	return append(out, payload...)
}

func av1SeqPayload() []byte {
	w := &bitWriter{}
	w.put(3, 0) // seq_profile
	w.put(1, 0) // still_picture
	w.put(1, 0) // reduced_still_picture_header
	// The scanner only needs the first five bits; pad to a plausible size.
	return append(w.bytes(), 0x0f, 0x00, 0x00, 0x00)
}

func av1FramePayload(key bool, rng *rand.Rand) []byte {
	w := &bitWriter{}
	w.put(1, 0) // show_existing_frame
	if key {
		w.put(2, 0) // KEY_FRAME
	} else {
		w.put(2, 1) // INTER_FRAME
	}
	w.put(1, 1) // show_frame
	body := make([]byte, 8+rng.Intn(16))
	rng.Read(body)
	return append(w.bytes(), body...)
}

// --- RTP packetization for the dialogue stream ---------------------------

// PacketizeRTP splits payload into RTP packets with a fixed clock rate and
// returns the serialized packets. Only the header timestamp matters for
// timeline checks; the dialogue track's media clock is driven by timestamps.
func PacketizeRTP(payload []byte, ssrc uint32, payloadType uint8, clockRate uint32, frameRate int, perPacket int) ([][]byte, error) {
	if perPacket <= 0 || frameRate <= 0 || clockRate == 0 {
		return nil, fmt.Errorf("bitstream: invalid packetization parameters")
	}
	var packets [][]byte
	var seq uint16
	var ts uint32
	for off := 0; off < len(payload); off += perPacket {
		end := off + perPacket
		if end > len(payload) {
			end = len(payload)
		}
		p := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    payloadType,
				SequenceNumber: seq,
				Timestamp:      ts,
				SSRC:           ssrc,
				Marker:         end == len(payload),
			},
			Payload: payload[off:end],
		}
		buf, err := p.Marshal()
		if err != nil {
			return nil, err
		}
		packets = append(packets, buf)
		seq++
		ts += clockRate / uint32(frameRate)
	}
	return packets, nil
}

// ParseRTP decodes a serialized RTP packet's header, reporting malformed
// packets as byte-range faults.
func ParseRTP(buf []byte) (*rtp.Packet, *fault.Fault) {
	var p rtp.Packet
	if err := p.Unmarshal(buf); err != nil {
		return nil, &fault.Fault{Kind: fault.KindIncompleteHeader,
			Bytes: &fault.ByteRange{Start: 0, End: int64(len(buf))}, Detail: "RTP parse: " + err.Error()}
	}
	return &p, nil
}

// RTPTimestampU32 exposes the raw header timestamp as a uint32 for the
// timeline tracker.
func RTPTimestampU32(p *rtp.Packet) uint32 { return p.Timestamp }
