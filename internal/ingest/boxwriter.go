package ingest

import "encoding/binary"

// This file holds the minimal ISO BMFF writer used to generate fixtures. The
// production tool never renders media; these helpers only emit metadata boxes.

// WriteBox wraps one or more payload parts in an ISO BMFF box.
func WriteBox(typ string, parts ...[]byte) []byte {
	if len(typ) != 4 {
		panic("box type must be 4 bytes")
	}
	payloadLen := 0
	for _, p := range parts {
		payloadLen += len(p)
	}
	out := make([]byte, 0, 8+payloadLen)
	hdr := make([]byte, 8)
	binary.BigEndian.PutUint32(hdr, uint32(8+payloadLen))
	copy(hdr[4:], typ)
	out = append(out, hdr...)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// WriteFullBox prefixes version+flags (full box header payload convention).
func WriteFullBox(version byte, flags uint32, body []byte) []byte {
	out := []byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}
	return append(out, body...)
}

// WriteMtim emits one custom timeline-item box consumed by ParseMP4.
func WriteMtim(id uint32, tick, duration uint64, inputBytes uint32) []byte {
	p := append(beU32(id), beU64(tick)...)
	p = append(p, beU64(duration)...)
	p = append(p, beU32(inputBytes)...)
	return WriteBox("mtim", p)
}

// WriteMtrt emits a raw rotation descriptor box.
func WriteMtrt(rawRotation uint32) []byte {
	return WriteBox("mtrt", beU32(rawRotation))
}

func beU64(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

func beU32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}
