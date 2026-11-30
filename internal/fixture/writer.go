// Package fixture generates deterministic CMAF/fMP4 init segments and media
// segments in memory, including four classes of injectable faults. No external
// sample files are used: every byte derives from the PRNG seeded by the demo
// --seed flag, so a given seed always reproduces identical files and offsets.
package fixture

import (
	"encoding/binary"
)

// u16/u32/u64 append big-endian fixed-width integers.
func u16(v uint16) []byte {
	b := make([]byte, 2)
	binary.BigEndian.PutUint16(b, v)
	return b
}

func u32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

func u64(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

// box wraps a payload with an 8-byte ISOBMFF header carrying the total size.
func box(typ string, body []byte) []byte {
	hdr := make([]byte, 8)
	binary.BigEndian.PutUint32(hdr, uint32(8+len(body)))
	copy(hdr[4:], typ)
	return append(hdr, body...)
}

// fullBox builds a version/flags header (4 bytes) before the payload.
func fullBox(typ string, version byte, flags uint32, payload []byte) []byte {
	body := make([]byte, 0, 4+len(payload))
	body = append(body, version, byte(flags>>16), byte(flags>>8), byte(flags))
	body = append(body, payload...)
	return box(typ, body)
}

// ftyp builds a file-type box (also used for segment styp).
func ftyp(typ, major string, brands ...string) []byte {
	body := make([]byte, 0, 8+4*len(brands))
	body = append(body, []byte(major)...)
	body = append(body, u32(0x00000200)...) // minor version
	for _, b := range brands {
		body = append(body, []byte(b)...)
	}
	return box(typ, body)
}

// mvhd builds a version-0 movie header with the given movie timescale.
func mvhd(timescale uint32) []byte {
	body := make([]byte, 0, 100)
	body = append(body, make([]byte, 8)...)  // creation/modification time
	body = append(body, u32(timescale)...)   // timescale
	body = append(body, u32(0)...)           // duration (unknown)
	body = append(body, u32(0x00010000)...)  // rate 1.0
	body = append(body, u16(0x0100)...)      // volume 1.0
	body = append(body, make([]byte, 10)...) // reserved
	body = append(body, identityMatrix()...) // matrix
	body = append(body, make([]byte, 24)...) // pre-defined
	body = append(body, u32(2)...)           // next track id
	return fullBox("mvhd", 0, 0, body)
}

func identityMatrix() []byte {
	return concat(
		u32(0x00010000), u32(0), u32(0),
		u32(0), u32(0x00010000), u32(0),
		u32(0), u32(0), u32(0x40000000),
	)
}

// tkhd builds a minimal version-0 track header.
func tkhd(trackID uint32, video bool) []byte {
	body := make([]byte, 0, 92)
	body = append(body, make([]byte, 8)...) // creation/modification
	body = append(body, u32(trackID)...)
	body = append(body, u32(0)...)          // reserved
	body = append(body, u32(0)...)          // duration
	body = append(body, make([]byte, 8)...) // reserved
	body = append(body, u16(0)...)          // layer/alt-group
	if video {
		body = append(body, u16(0)...) // volume 0
	} else {
		body = append(body, u16(0x0100)...)
	}
	body = append(body, u16(0)...) // reserved
	body = append(body, identityMatrix()...)
	body = append(body, u32(0x01400000)...)   // width 320.0
	body = append(body, u32(0x00D20000)...)   // height 210.0
	return fullBox("tkhd", 0, 0x000007, body) // track_enabled|in_movie|in_preview
}

// mdhd builds the media header carrying the representation timescale.
func mdhd(timescale uint32) []byte {
	body := make([]byte, 0, 32)
	body = append(body, make([]byte, 8)...)
	body = append(body, u32(timescale)...)
	body = append(body, u32(0)...)      // duration unknown
	body = append(body, u16(0x55C4)...) // language 'und'
	body = append(body, u16(0)...)
	return fullBox("mdhd", 0, 0, body)
}

// hdlr identifies the media handler type.
func hdlr(handler string) []byte {
	body := make([]byte, 0, 33)
	body = append(body, u32(0)...) // pre-defined
	body = append(body, []byte(handler)...)
	body = append(body, make([]byte, 12)...) // reserved
	body = append(body, 0)                   // empty name
	return box("hdlr", body)
}

// emptyStbl builds the four mandatory empty sample-table boxes plus a minimal
// stsd placeholder. Sizes stay internally consistent; payloads are synthetic
// because the library never decodes samples.
func emptyStbl(handler string) []byte {
	sampleEntry := sampleEntryBox(handler)
	stsd := fullBox("stsd", 0, 0, append(u32(1), sampleEntry...))
	empty := func(typ string, entries uint32) []byte {
		return fullBox(typ, 0, 0, u32(entries))
	}
	stbl := box("stbl", concat(
		stsd, empty("stts", 0), empty("stsc", 0),
		fullBox("stsz", 0, 0, concat(u32(0), u32(0))),
		empty("stco", 0),
	))
	return stbl
}

func sampleEntryBox(handler string) []byte {
	typ := "encv"
	if handler == "soun" {
		typ = "enca"
	}
	body := make([]byte, 0, 86)
	body = append(body, make([]byte, 6)...)  // reserved
	body = append(body, u16(1)...)           // data reference index
	body = append(body, make([]byte, 16)...) // coding/stream fields
	body = append(body, u16(320)...)
	body = append(body, u16(210)...)         // width/height (ignored for audio)
	body = append(body, box("avcC", nil)...) // codec config placeholder
	return box(typ, body)
}

// minf assembles media information (vmhd/smhd, dinf/dref, stbl).
func minf(handler string) []byte {
	var mediaInfo []byte
	if handler == "soun" {
		mediaInfo = fullBox("smhd", 0, 0, u32(0))
	} else {
		mediaInfo = fullBox("vmhd", 0, 1, make([]byte, 8))
	}
	url := fullBox("url ", 0, 1, nil) // self-contained flag
	dref := fullBox("dref", 0, 0, append(u32(1), url...))
	dinf := box("dinf", dref)
	return box("minf", concat(mediaInfo, dinf, emptyStbl(handler)))
}

// trex is the track-extends box required for fragmented movie decoding.
func trex(trackID uint32) []byte {
	body := make([]byte, 0, 20)
	body = append(body, u32(trackID)...)
	body = append(body, u32(1)...) // default sample description index
	body = append(body, u32(0)...) // default sample duration
	body = append(body, u32(0)...) // default sample size
	body = append(body, u32(0)...) // default sample flags
	return fullBox("trex", 0, 0, body)
}

// InitSegment builds a complete, structurally consistent fMP4 init segment.
func InitSegment(timescale uint32, trackID uint32, video bool) []byte {
	handler := "soun"
	if video {
		handler = "vide"
	}
	mdia := box("mdia", concat(mdhd(timescale), hdlr(handler), minf(handler)))
	trak := box("trak", concat(tkhd(trackID, video), mdia))
	mvex := box("mvex", trex(trackID))
	moov := box("moov", concat(mvhd(1000), trak, mvex))
	return concat(ftyp("ftyp", "iso5", "iso5", "iso6", "mp41", "dash"), moov)
}

func concat(parts ...[]byte) []byte {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	out := make([]byte, 0, n)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}
