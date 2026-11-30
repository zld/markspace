// Package fixture generates synthetic TS, fMP4 and RTP reference samples
// used by tests and by the regress command. No external media is used.
package fixture

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/pion/rtp"
)

// TSSample is one synthetic PES sample in 90kHz ticks.
type TSSample struct {
	PTS, DTS int64
}

// MarshalTS builds a minimal MPEG-TS segment: PAT, PMT and one PES packet
// per sample on a single video stream.
func MarshalTS(samples []TSSample) []byte {
	const pmtPID, strmPID = 0x100, 0x101
	var out []byte
	out = append(out, tsPacket(0, true, patSection(pmtPID), 0)...)
	out = append(out, tsPacket(pmtPID, true, pmtSection(strmPID), 0)...)
	cc := 0
	for _, s := range samples {
		out = append(out, tsPacket(strmPID, true, pesPacket(s), cc)...)
		cc = (cc + 1) & 0xf
	}
	return out
}

func tsPacket(pid uint16, pusi bool, payload []byte, cc int) []byte {
	pkt := make([]byte, 188)
	pkt[0] = 0x47
	if pusi {
		pkt[1] = 0x40
	}
	pkt[1] |= byte(pid >> 8)
	pkt[2] = byte(pid)
	stuff := 184 - len(payload)
	if stuff <= 0 {
		pkt[3] = 0x10 | byte(cc)
		copy(pkt[4:], payload[:184])
		return pkt
	}
	// adaptation field stuffing
	pkt[3] = 0x30 | byte(cc)
	pkt[4] = byte(stuff - 1)
	if stuff-1 > 0 {
		pkt[5] = 0x00 // flags
	}
	copy(pkt[4+stuff:], payload)
	return pkt
}

func patSection(pmtPID uint16) []byte {
	body := []byte{0x00, 0x01, 0xc1, 0x00, 0x00} // tsid, version, sec, last
	body = append(body, 0x00, 0x01, 0xe0|byte(pmtPID>>8), byte(pmtPID))
	body = append(body, 0, 0, 0, 0) // CRC (unchecked)
	l := len(body)
	sec := []byte{0x00, 0x00, 0xb0 | byte(l>>8), byte(l)} // pointer, table_id, length
	return append(sec, body...)
}

func pmtSection(strmPID uint16) []byte {
	sec := []byte{0x00, 0x02, 0xb0, 0x00}
	body := []byte{0x00, 0x01, 0xc1, 0x00, 0x00}
	body = append(body, 0xe0|byte(strmPID>>8), byte(strmPID)) // PCR pid
	body = append(body, 0xf0, 0x00)                           // program info len
	body = append(body, 0x1b, 0xe0|byte(strmPID>>8), byte(strmPID), 0xf0, 0x00)
	body = append(body, 0, 0, 0, 0)
	l := len(body)
	sec[2] |= byte(l >> 8)
	sec[3] = byte(l)
	return append(sec, body...)
}

func pesPacket(s TSSample) []byte {
	pes := []byte{0x00, 0x00, 0x01, 0xe0, 0x00, 0x00, 0x80, 0xc0, 0x0a}
	pes = append(pes, encodePTS(0x3, s.PTS)...)
	pes = append(pes, encodePTS(0x1, s.DTS)...)
	return append(pes, 0, 0, 0, 0) // tiny payload
}

func encodePTS(prefix byte, v int64) []byte {
	v &= (1 << 33) - 1
	return []byte{
		prefix<<4 | byte((v>>30)&0x07)<<1 | 1,
		byte(v >> 22),
		byte((v>>15)&0x7f)<<1 | 1,
		byte(v >> 7),
		byte(v&0x7f)<<1 | 1,
	}
}

// FMP4Params describes a synthetic single-fragment fMP4 segment.
type FMP4Params struct {
	Timescale uint32
	TrackID   uint32
	Tfdt      uint64
	Durations []uint32
	CTS       []int32 // composition time offsets; nil means zero
}

func box(typ string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
	copy(b[4:8], typ)
	copy(b[8:], payload)
	return b
}

func fullbox(typ string, version byte, flags uint32, payload []byte) []byte {
	p := []byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}
	return box(typ, append(p, payload...))
}

func u32(v uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return b[:]
}

// MarshalFMP4 builds a minimal fMP4 segment with one moof/mdat. The writer
// is hand-rolled so tests control exact tfdt/trun values; parsing uses
// go-mp4.
func MarshalFMP4(p FMP4Params) ([]byte, error) {
	if p.Timescale == 0 {
		return nil, fmt.Errorf("timescale must be positive")
	}
	var out []byte
	out = append(out, box("ftyp", append(append([]byte("isom"), u32(1)...), []byte("isom")...))...)

	mvhd := append(append(append([]byte{}, u32(0)...), u32(0)...), u32(p.Timescale)...)
	mvhd = append(mvhd, u32(0)...)                   // duration
	mvhd = append(mvhd, u32(0x00010000)...)          // rate
	mvhd = append(mvhd, []byte{0x01, 0x00, 0, 0}...) // volume + reserved
	mvhd = append(mvhd, make([]byte, 8)...)          // reserved
	mvhd = append(mvhd, matrix()...)                 // matrix
	mvhd = append(mvhd, make([]byte, 24)...)         // predefined
	mvhd = append(mvhd, u32(2)...)                   // next track id
	tkhd := append(append(append([]byte{}, u32(0)...), u32(0)...), u32(p.TrackID)...)
	tkhd = append(tkhd, u32(0)...) // reserved
	tkhd = append(tkhd, u32(0)...) // duration
	tkhd = append(tkhd, make([]byte, 8)...)
	tkhd = append(tkhd, make([]byte, 8)...) // layer/group/volume/reserved
	tkhd = append(tkhd, matrix()...)
	tkhd = append(tkhd, u32(0)...) // width
	tkhd = append(tkhd, u32(0)...) // height
	mdhd := append(append(append([]byte{}, u32(0)...), u32(0)...), u32(p.Timescale)...)
	mdhd = append(mdhd, u32(0)...)                   // duration
	mdhd = append(mdhd, []byte{0x55, 0xc4, 0, 0}...) // language + predefined
	hdlr := append(append([]byte{}, u32(0)...), []byte("vide")...)
	hdlr = append(hdlr, make([]byte, 12)...)
	hdlr = append(hdlr, 0) // name
	moov := box("moov", concat(
		fullbox("mvhd", 0, 0, mvhd),
		box("trak", concat(
			fullbox("tkhd", 0, 3, tkhd),
			box("mdia", concat(
				fullbox("mdhd", 0, 0, mdhd),
				fullbox("hdlr", 0, 0, hdlr),
				box("minf", box("stbl", nil)),
			)),
		)),
	))
	out = append(out, moov...)

	trun := u32(uint32(len(p.Durations)))
	for i, d := range p.Durations {
		cts := int32(0)
		if p.CTS != nil {
			cts = p.CTS[i]
		}
		trun = append(trun, concat(u32(d), u32(4), u32(uint32(cts)))...)
	}
	tfdt := make([]byte, 8)
	binary.BigEndian.PutUint64(tfdt, p.Tfdt)
	moof := box("moof", concat(
		fullbox("mfhd", 0, 0, u32(1)),
		box("traf", concat(
			fullbox("tfhd", 0, 0, u32(p.TrackID)),
			fullbox("tfdt", 1, 0, tfdt),
			fullbox("trun", 1, 0x000100|0x000200|0x000800, trun),
		)),
	))
	out = append(out, moof...)
	out = append(out, box("mdat", make([]byte, 4*len(p.Durations)))...)
	return out, nil
}

func matrix() []byte {
	m := make([]byte, 36)
	binary.BigEndian.PutUint32(m[0:4], 0x10000)
	binary.BigEndian.PutUint32(m[16:20], 0x10000)
	binary.BigEndian.PutUint32(m[32:36], 0x40000000)
	return m
}

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// MarshalRTPRef builds a length-prefixed RTP capture with the given 32-bit
// timestamps, used as a reference clock track.
func MarshalRTPRef(timestamps []uint32) ([]byte, error) {
	var buf bytes.Buffer
	for i, ts := range timestamps {
		pkt := rtp.Packet{
			Header:  rtp.Header{Version: 2, SequenceNumber: uint16(i), Timestamp: ts, SSRC: 1},
			Payload: []byte{0},
		}
		raw, err := pkt.Marshal()
		if err != nil {
			return nil, err
		}
		var ln [2]byte
		binary.BigEndian.PutUint16(ln[:], uint16(len(raw)))
		buf.Write(ln[:])
		buf.Write(raw)
	}
	return buf.Bytes(), nil
}
