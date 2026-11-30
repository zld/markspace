package fixture

import "bytes"

func writeMvhd(out *bytes.Buffer, timescale, duration uint32) {
	var payload bytes.Buffer
	payload.Write(putU32(0)) // creation
	payload.Write(putU32(0)) // modification
	payload.Write(putU32(timescale))
	payload.Write(putU32(duration))
	payload.Write(putU32(0x00010000)) // rate 1.0
	payload.Write([]byte{0x01, 0x00}) // volume 1.0
	payload.Write(make([]byte, 10))   // reserved
	payload.Write(make([]byte, 36))   // identity matrix
	payload.Write(make([]byte, 24))   // pre-defined
	payload.Write(putU32(2))          // next track ID
	writeFullBoxTo(out, "mvhd", 0, 0, payload.Bytes())
}

func writeTrak(out *bytes.Buffer, trackID uint32, tb *builtTrack) {
	body := new(bytes.Buffer)
	writeTkhd(body, trackID, tb.spec.Timescale, uint32(len(tb.sizes))*tb.delta)
	writeMdia(body, trackID, tb)
	writeBoxTo(out, "trak", body.Bytes())
}

func writeTkhd(out *bytes.Buffer, trackID, timescale, duration uint32) {
	var p bytes.Buffer
	p.Write(putU32(0)) // creation time
	p.Write(putU32(0)) // modification time
	p.Write(putU32(trackID))
	p.Write(putU32(0)) // reserved0
	p.Write(putU32(duration))
	p.Write(make([]byte, 8))    // reserved1 [2]uint32
	p.Write(putU16(0))          // layer
	p.Write(putU16(0))          // alternate group
	p.Write(putU16(0))          // volume
	p.Write(putU16(0))          // reserved2
	p.Write(make([]byte, 36))   // matrix [9]int32
	p.Write(putU32(0x00480000)) // width
	p.Write(putU32(0x00480000)) // height
	writeFullBoxTo(out, "tkhd", 0, 0x000003, p.Bytes())
}

func writeMdia(out *bytes.Buffer, trackID uint32, tb *builtTrack) {
	body := new(bytes.Buffer)
	writeMdhd(body, tb.spec.Timescale, uint32(len(tb.sizes))*tb.delta)
	writeHdlr(body, tb.spec.Handler)
	writeMinf(body, trackID, tb)
	writeBoxTo(out, "mdia", body.Bytes())
}

func writeMdhd(out *bytes.Buffer, timescale, duration uint32) {
	var p bytes.Buffer
	p.Write(putU32(0))
	p.Write(putU32(0))
	p.Write(putU32(timescale))
	p.Write(putU32(duration))
	p.Write([]byte{0x55, 0xC4}) // language 'und'
	p.Write([]byte{0, 0})       // quality
	writeFullBoxTo(out, "mdhd", 0, 0, p.Bytes())
}

func writeHdlr(out *bytes.Buffer, handler string) {
	var p bytes.Buffer
	p.Write(putU32(0)) // pre-defined
	p.Write(fourCC(handler))
	p.Write(make([]byte, 12)) // reserved
	p.Write([]byte(handler + " handler\x00"))
	writeFullBoxTo(out, "hdlr", 0, 0, p.Bytes())
}

func writeMinf(out *bytes.Buffer, trackID uint32, tb *builtTrack) {
	body := new(bytes.Buffer)
	// Minimal media header for the handler type.
	mh := "vmhd"
	if tb.spec.Handler == "soun" {
		mh = "smhd"
	}
	writeFullBoxTo(body, mh, 0, 1, make([]byte, 4))
	// dinf -> dref -> url (self-contained reference, flag=1).
	var url bytes.Buffer
	writeFullBoxTo(&url, "url ", 0, 1, nil)
	var dref bytes.Buffer
	dref.Write(putU32(1)) // entry count
	dref.Write(url.Bytes())
	var dinf bytes.Buffer
	writeFullBoxTo(&dinf, "dref", 0, 0, dref.Bytes())
	writeBoxTo(body, "dinf", dinf.Bytes())
	writeStbl(body, tb)
	writeBoxTo(out, "minf", body.Bytes())
}

func writeStbl(out *bytes.Buffer, tb *builtTrack) {
	body := new(bytes.Buffer)
	writeStsd(body, tb)
	writeStts(body, uint32(len(tb.sizes)), tb.delta)
	writeStsc(body, uint32(len(tb.sizes)))
	tb.writeStco(body)
	writeStsz(body, tb.sizes)
	if tb.spec.KeyEvery > 0 {
		writeStss(body, tb.syncs)
	}
	if tb.spec.HasCTTS {
		writeCtts(body, uint32(len(tb.sizes)))
	}
	writeBoxTo(out, "stbl", body.Bytes())
}

func writeStsd(out *bytes.Buffer, tb *builtTrack) {
	var p bytes.Buffer
	p.Write(putU32(1)) // one entry
	// Opaque synthetic sample entry: standard 8-byte entry header followed by
	// deterministic codec-config bytes. The parser captures this verbatim and
	// the remuxer must reproduce it exactly.
	var entry bytes.Buffer
	entry.Write(fourCC(tb.spec.Codec4CC))
	entry.Write(make([]byte, 6))    // reserved
	entry.Write(putU16(1))          // data reference index
	entry.Write(putU32(0x4D454449)) // magic 'MEDI' marker config
	entry.Write(putU32(uint32(tb.spec.SampleLen)))
	writeBoxTo(&p, tb.spec.Codec4CC, entry.Bytes())
	writeFullBoxTo(out, "stsd", 0, 0, p.Bytes())
}

func writeStts(out *bytes.Buffer, count, delta uint32) {
	var p bytes.Buffer
	p.Write(putU32(1))
	p.Write(putU32(count))
	p.Write(putU32(delta))
	writeFullBoxTo(out, "stts", 0, 0, p.Bytes())
}

func writeStsc(out *bytes.Buffer, count uint32) {
	var p bytes.Buffer
	p.Write(putU32(1))
	p.Write(putU32(1)) // first chunk (1-based)
	p.Write(putU32(count))
	p.Write(putU32(1)) // sample description index
	writeFullBoxTo(out, "stsc", 0, 0, p.Bytes())
}

func writeStsz(out *bytes.Buffer, sizes []uint32) {
	var p bytes.Buffer
	p.Write(putU32(0)) // uniform size = 0 -> table present
	p.Write(putU32(uint32(len(sizes))))
	for _, s := range sizes {
		p.Write(putU32(s))
	}
	writeFullBoxTo(out, "stsz", 0, 0, p.Bytes())
}

func writeStss(out *bytes.Buffer, syncs []uint32) {
	var p bytes.Buffer
	p.Write(putU32(uint32(len(syncs))))
	for _, s := range syncs {
		p.Write(putU32(s))
	}
	writeFullBoxTo(out, "stss", 0, 0, p.Bytes())
}

func writeCtts(out *bytes.Buffer, count uint32) {
	var p bytes.Buffer
	p.Write(putU32(1))
	p.Write(putU32(count))
	p.Write(putU32(2)) // fixed +2 tick composition offset
	writeFullBoxTo(out, "ctts", 0, 0, p.Bytes())
}

func (tb *builtTrack) writeStco(out *bytes.Buffer) {
	var p bytes.Buffer
	p.Write(putU32(1)) // entry count
	p.Write(putU32(0)) // placeholder chunk offset, patched after layout
	writeFullBoxTo(out, "stco", 0, 0, p.Bytes())
}

func fourCC(s string) []byte {
	b := []byte(s)
	for len(b) < 4 {
		b = append(b, ' ')
	}
	return b[:4]
}

func writeBoxTo(out *bytes.Buffer, typ string, payload []byte) {
	hdr := make([]byte, 8)
	putU32Into(hdr, uint32(8+len(payload)))
	copy(hdr[4:], fourCC(typ))
	out.Write(hdr)
	out.Write(payload)
}

func writeFullBoxTo(out *bytes.Buffer, typ string, version byte, flags uint32, payload []byte) {
	body := make([]byte, 4, 4+len(payload))
	body[0] = version
	body[1] = byte(flags >> 16)
	body[2] = byte(flags >> 8)
	body[3] = byte(flags)
	body = append(body, payload...)
	writeBoxTo(out, typ, body)
}

func putU32Into(b []byte, v uint32) {
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
}
