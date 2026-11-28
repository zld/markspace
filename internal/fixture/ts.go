package fixture

import (
	"encoding/binary"

	"github.com/pion/rtp"
)

// MPEG-TS fixture generation.
//
// A TS file places the PAT in packet 0 and the PMT in packet 1, then writes PES
// data for one H.264 video PID (0x0100) and one AAC audio PID (0x0101). PES
// units are padded with an adaptation field so every unit starts a fresh
// packet. All timestamps are in the 90 kHz clock.

const (
	TSPacketSize      = 188
	TSVideoPID        = 0x0100
	TSAudioPID        = 0x0101
	TSSamplesPerTrack = 5
)

// tsPTSStart is the first presentation timestamp of the video stream. It is
// deliberately non-zero so a non-zero start time is exercised.
const tsPTSStart = 126000

// TSNormal returns a well-formed two-track MPEG-TS file.
func TSNormal() []byte { return buildTS(false) }

// TSCorrupt returns the normal TS file with the sync byte of one packet
// clobbered, so a corrupt-packet fault is reported at a known offset.
func TSCorrupt() []byte {
	b := buildTS(false)
	// Corrupt packet 4 (offset 3*188), which carries PES data.
	off := 3 * TSPacketSize
	b[off] = 0x00
	return b
}

// TSWrap returns a TS file whose video PTS crosses the 33-bit modulus.
func TSWrap() []byte { return buildTS(true) }

func buildTS(wrap bool) []byte {
	var out []byte
	out = append(out, buildPAT()...)
	out = append(out, buildPMT()...)

	videoPTS := int64(tsPTSStart)
	if wrap {
		videoPTS = (int64(1) << 33) - 9000
	}
	audioPTS := int64(tsPTSStart)

	for i := 0; i < TSSamplesPerTrack; i++ {
		payload := PayloadFor(TSVideoPID, i, 120)
		out = append(out, buildPES(TSVideoPID, videoPTS, payload)...)
		out = append(out, buildPES(TSAudioPID, audioPTS, PayloadFor(TSAudioPID, i, 64))...)
		videoPTS += 3000
		audioPTS += 1920
		if wrap && videoPTS >= int64(1)<<33 {
			videoPTS -= int64(1) << 33
		}
	}
	return out
}

func buildPAT() []byte {
	// pointer_field=0, table_id=0, section_length, tsid, version, section, last
	// then one program entry, CRC (zero-filled: the demuxer does not validate).
	entry := make([]byte, 8)
	binary.BigEndian.PutUint16(entry[0:], 1)             // program_number
	binary.BigEndian.PutUint16(entry[2:], 0xE000|0x0100) // PMT PID 0x0100? use 0x0010
	// Use PID 0x0010 for the PMT.
	binary.BigEndian.PutUint16(entry[2:], 0xE000|0x0010)
	section := make([]byte, 0, 16)
	section = append(section, 0x00) // table_id
	// section_length counts the 5 bytes from transport_stream_id through
	// last_section_number, the entries, and the 4-byte CRC.
	sectionLen := 5 + len(entry) + 4
	section = append(section, byte(0xB0|((sectionLen>>8)&0x0F)), byte(sectionLen&0xFF))
	section = append(section, 0x00, 0x01) // transport_stream_id
	section = append(section, 0xC1)       // version/current_next
	section = append(section, 0x00, 0x00) // section_number, last_section
	section = append(section, entry...)
	section = append(section, 0, 0, 0, 0) // CRC placeholder
	// A PSI payload begins with pointer_field; zero means the section starts
	// immediately after it.
	return packet(0x0000, true, append([]byte{0x00}, section...))
}

func buildPMT() []byte {
	var es []byte
	es = append(es, 0x1B) // stream_type: H.264
	es = append(es, 0xE0|byte((TSVideoPID>>8)&0x1F), byte(TSVideoPID&0xFF))
	es = append(es, 0xF0, 0x00) // ES info length 0
	es = append(es, 0x0F)       // stream_type: AAC ADTS
	es = append(es, 0xE0|byte((TSAudioPID>>8)&0x1F), byte(TSAudioPID&0xFF))
	es = append(es, 0xF0, 0x00)

	section := make([]byte, 0, 32)
	section = append(section, 0x02)
	sectionLen := 9 + len(es) + 4
	section = append(section, byte(0xB0|((sectionLen>>8)&0x0F)), byte(sectionLen&0xFF))
	section = append(section, 0x00, 0x01) // program_number
	section = append(section, 0xC1)
	section = append(section, 0x00, 0x00)
	section = append(section, 0xE0|0x01, 0x00) // PCR PID (unused)
	section = append(section, 0xF0, 0x00)      // program info length
	section = append(section, es...)
	section = append(section, 0, 0, 0, 0)
	return packet(0x0010, true, append([]byte{0x00}, section...))
}

func buildPES(pid uint16, pts int64, payload []byte) []byte {
	header := make([]byte, 9)
	header[0], header[1], header[2] = 0x00, 0x00, 0x01
	header[3] = 0xE0                // video or audio; the demuxer does not branch on it
	bodyLen := len(payload) + 8 + 5 // flags/header fields + PTS
	if bodyLen <= 0xFFFF {
		binary.BigEndian.PutUint16(header[4:], uint16(bodyLen))
	}
	header[6] = 0x80 // '10' marker
	header[7] = 0x80 // PTS only
	header[8] = 0x05 // header data length

	stream := append(header, encodePESTimestamp(pts)...)
	stream = append(stream, payload...)
	// One PES per TS packet: pad with an adaptation field.
	return packetWithPayload(pid, true, stream)
}

// packet builds a single TS packet carrying section bytes as payload with an
// adaptation field that absorbs the remaining space.
func packet(pid uint16, pusi bool, payload []byte) []byte {
	return packetWithPayload(pid, pusi, payload)
}

// packetWithPayload fills one 188-byte TS packet. If payload is short, the
// adaptation field is extended; if it is too long, it is truncated (fixtures
// keep PES units below one packet).
func packetWithPayload(pid uint16, pusi bool, payload []byte) []byte {
	pkt := make([]byte, TSPacketSize)
	pkt[0] = 0x47
	hi := byte(pid >> 8)
	if pusi {
		hi |= 0x40
	}
	pkt[1] = hi
	pkt[2] = byte(pid)
	remaining := TSPacketSize - 4
	if len(payload) >= remaining {
		// No adaptation field; truncate to fit.
		pkt[3] = 0x10
		copy(pkt[4:], payload[:remaining])
		return pkt
	}
	afLen := remaining - len(payload) - 1
	pkt[3] = 0x30 // adaptation + payload
	if afLen < 1 {
		pkt[3] = 0x10
		copy(pkt[4:], payload)
		return pkt
	}
	pkt[4] = byte(afLen)
	if afLen >= 2 {
		// adaptation_field_length includes the flags byte
		pkt[5] = 0x00
		for i := 6; i < 5+afLen; i++ {
			pkt[i] = 0xFF
		}
	}
	copy(pkt[5+afLen:], payload)
	return pkt
}

func encodePESTimestamp(pts int64) []byte {
	return []byte{
		byte(0x21 | ((pts >> 29) & 0x0E)),
		byte(pts >> 22),
		byte(0x01 | ((pts >> 14) & 0xFE)),
		byte(pts >> 7),
		byte(0x01 | ((pts << 1) & 0xFE)),
	}
}

// RTP fixture generation.
//
// The RTP fixture is a length-prefixed record stream: [uint32 length][packet].
// The first half of the timestamps sits near the top of the 32-bit range and
// the second half wraps past it, so the unique-only unwrapper must repair
// exactly one wrap.

// RTPSampleCount is the number of RTP packets the wrapped fixture contains.
const RTPSampleCount = 6

// RTPSSRC is the synchronization source of the synthetic RTP stream. It is also
// the stream's track id.
const RTPSSRC = 0xCAFEBABE

// RTPWrapped returns a validated RTP stream whose timestamps wrap once.
func RTPWrapped() []byte { return buildRTP(false) }

// RTPOtherSSRC returns a valid RTP stream whose single SSRC differs from
// RTPSSRC, so a manifest that declares RTPSSRC finds the declared track absent
// while the container itself is well formed.
func RTPOtherSSRC() []byte {
	const other = 0x0BADF00D
	packets := make([][]byte, 0, RTPSampleCount)
	for i := 0; i < RTPSampleCount; i++ {
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    96,
				SequenceNumber: uint16(1 + i),
				Timestamp:      uint32(90000 * (i + 1)),
				SSRC:           other,
				Marker:         i == RTPSampleCount-1,
			},
			Payload: PayloadFor(other, i, 32),
		}
		raw, err := pkt.Marshal()
		if err != nil {
			panic(err)
		}
		packets = append(packets, raw)
	}
	return packRTP(packets)
}

// RTPCorrupt returns the wrapped fixture with one packet truncated to an
// invalid RTP header.
func RTPCorrupt() []byte {
	packets, _ := rtpPackets(false)
	packets[3] = packets[3][:1] // one byte is not a valid RTP header
	return packRTP(packets)
}

func buildRTP(corrupt bool) []byte {
	packets, _ := rtpPackets(corrupt)
	return packRTP(packets)
}

func rtpPackets(corrupt bool) ([][]byte, []uint32) {
	const ssrc = RTPSSRC
	start := uint32(0xFFFFFF00)
	packets := make([][]byte, 0, RTPSampleCount)
	stamps := make([]uint32, 0, RTPSampleCount)
	for i := 0; i < RTPSampleCount; i++ {
		ts := start + uint32(i)*3000
		stamps = append(stamps, ts)
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    96,
				SequenceNumber: uint16(1000 + i),
				Timestamp:      ts,
				SSRC:           ssrc,
				Marker:         i == RTPSampleCount-1,
			},
			Payload: PayloadFor(ssrc, i, 32),
		}
		raw, err := pkt.Marshal()
		if err != nil {
			panic(err)
		}
		packets = append(packets, raw)
	}
	return packets, stamps
}

func packRTP(packets [][]byte) []byte {
	var out []byte
	for _, p := range packets {
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], uint32(len(p)))
		out = append(out, hdr[:]...)
		out = append(out, p...)
	}
	return out
}
