// Package media parses locally generated MP4 segments, detects silence on
// the sample timeline and computes content fingerprints with source-backed
// deduplication. All timing comes from per-sample deltas, never from an
// assumed fixed frame rate.
package media

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"

	"mediasync/model"
)

// Sample is one timed media sample on the segment-local timeline.
type Sample struct {
	Index     int    // 0-based sample index
	Offset    int64  // byte offset inside the segment file
	Size      uint32 // payload size in bytes
	StartNS   int64  // start time relative to segment origin (ns)
	DeltaNS   int64  // per-sample duration from stts (ns) — supports VFR
	StartTick uint64 // exact start in media timescale ticks
	DeltaTick uint32 // exact per-sample delta in ticks
	Payload   []byte
	Silent    bool
}

// Segment is the parsed view of one MP4 media segment.
type Segment struct {
	Source    string
	Timescale uint32
	Samples   []Sample
	// MdatEnd is the declared end offset of the mdat box; FileSize is the
	// actual file size. A mismatch proves truncation.
	MdatEnd  int64
	FileSize int64
}

// boxWriter accumulates one ISO-BMFF box including nested children.
type boxWriter struct {
	typ  string
	body bytes.Buffer
}

func (b *boxWriter) writeRaw(p []byte) { b.body.Write(p) }

func (b *boxWriter) child(c *boxWriter) {
	b.writeBox(c)
}

func (b *boxWriter) writeBox(c *boxWriter) {
	payload := c.body.Bytes()
	size := uint32(8 + len(payload))
	_ = binary.Write(&b.body, binary.BigEndian, size)
	b.body.WriteString(c.typ)
	b.body.Write(payload)
}

func (b *boxWriter) bytes() []byte {
	var out bytes.Buffer
	payload := b.body.Bytes()
	_ = binary.Write(&out, binary.BigEndian, uint32(8+len(payload)))
	out.WriteString(b.typ)
	out.Write(payload)
	return out.Bytes()
}

func fullBox(version uint8, flags uint32) []byte {
	return []byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}
}

// WriteSpec describes a segment to generate.
type WriteSpec struct {
	Timescale uint32
	// Deltas are per-sample durations in timescale units (VFR capable).
	Deltas []uint32
	// Payloads are the sample bytes; silence is encoded as all-zero bytes.
	Payloads [][]byte
}

// WriteMP4 serializes a minimal but valid single-track MP4 (ftyp+moov+mdat)
// using the go-mp4 box model. stts carries one entry per distinct delta so
// variable frame rates are represented explicitly.
func WriteMP4(w io.WriteSeeker, spec WriteSpec) error {
	n := len(spec.Payloads)
	if n == 0 || n != len(spec.Deltas) {
		return model.NewError(model.CatMalformedMedia, "", "sample/delta count mismatch")
	}

	// ---- ftyp ----
	ftyp := &boxWriter{typ: "ftyp"}
	ftyp.writeRaw([]byte("isom"))
	_ = binary.Write(&ftyp.body, binary.BigEndian, uint32(0))
	ftyp.writeRaw([]byte("isom"))
	ftyp.writeRaw([]byte("mp41"))

	// ---- moov > mvhd ----
	mvhd := &boxWriter{typ: "mvhd"}
	mvhd.writeRaw(fullBox(0, 0))
	mvhdBody := make([]byte, 96)
	binary.BigEndian.PutUint32(mvhdBody[12:16], spec.Timescale)
	var totalTicks uint32
	for _, d := range spec.Deltas {
		totalTicks += d
	}
	binary.BigEndian.PutUint32(mvhdBody[16:20], totalTicks)
	mvhd.writeRaw(mvhdBody)

	// ---- moov > trak > tkhd / mdia ----
	tkhd := &boxWriter{typ: "tkhd"}
	tkhd.writeRaw(fullBox(0, 0x7)) // enabled, in movie, in preview
	tkhdBody := make([]byte, 80)
	binary.BigEndian.PutUint32(tkhdBody[12:16], 1) // track id
	binary.BigEndian.PutUint32(tkhdBody[20:24], totalTicks)
	tkhd.writeRaw(tkhdBody)

	mdhd := &boxWriter{typ: "mdhd"}
	mdhd.writeRaw(fullBox(0, 0))
	mdhdBody := make([]byte, 20) // v0 fixed fields incl. language + pre_defined
	binary.BigEndian.PutUint32(mdhdBody[8:12], spec.Timescale)
	binary.BigEndian.PutUint32(mdhdBody[12:16], totalTicks)
	mdhd.writeRaw(mdhdBody)

	hdlr := &boxWriter{typ: "hdlr"}
	hdlr.writeRaw(fullBox(0, 0))
	hdlr.writeRaw(make([]byte, 4)) // pre_defined
	hdlr.writeRaw([]byte("soun"))
	hdlr.writeRaw(make([]byte, 12))
	hdlr.writeRaw([]byte{0}) // name (empty string)

	// stsd with one generic mp4a sample entry (8 reserved + payload fields).
	mp4a := &boxWriter{typ: "mp4a"}
	mp4aBody := make([]byte, 28)
	binary.BigEndian.PutUint16(mp4aBody[8:10], 16)  // channel count
	binary.BigEndian.PutUint16(mp4aBody[10:12], 16) // sample size
	binary.BigEndian.PutUint32(mp4aBody[12:16], spec.Timescale)
	mp4a.writeRaw(mp4aBody)
	stsd := &boxWriter{typ: "stsd"}
	stsd.writeRaw(fullBox(0, 0))
	_ = binary.Write(&stsd.body, binary.BigEndian, uint32(1))
	stsd.child(mp4a)

	stts := &boxWriter{typ: "stts"}
	stts.writeRaw(fullBox(0, 0))
	entries := sttsEntries(spec.Deltas)
	_ = binary.Write(&stts.body, binary.BigEndian, uint32(len(entries)))
	for _, e := range entries {
		_ = binary.Write(&stts.body, binary.BigEndian, e.count)
		_ = binary.Write(&stts.body, binary.BigEndian, e.delta)
	}

	stsc := &boxWriter{typ: "stsc"}
	stsc.writeRaw(fullBox(0, 0))
	_ = binary.Write(&stsc.body, binary.BigEndian, uint32(1))
	_ = binary.Write(&stsc.body, binary.BigEndian, uint32(1)) // first chunk
	_ = binary.Write(&stsc.body, binary.BigEndian, uint32(1)) // samples per chunk
	_ = binary.Write(&stsc.body, binary.BigEndian, uint32(1)) // desc index

	stsz := &boxWriter{typ: "stsz"}
	stsz.writeRaw(fullBox(0, 0))
	_ = binary.Write(&stsz.body, binary.BigEndian, uint32(0)) // uniform size off
	_ = binary.Write(&stsz.body, binary.BigEndian, uint32(n))
	for _, p := range spec.Payloads {
		_ = binary.Write(&stsz.body, binary.BigEndian, uint32(len(p)))
	}

	// stco offset is patched after mdat is laid out.
	stco := &boxWriter{typ: "stco"}
	stco.writeRaw(fullBox(0, 0))
	_ = binary.Write(&stco.body, binary.BigEndian, uint32(1))
	_ = binary.Write(&stco.body, binary.BigEndian, uint32(0)) // chunk offset, patched later

	stbl := &boxWriter{typ: "stbl"}
	stbl.child(stsd)
	stbl.child(stts)
	stbl.child(stsc)
	stbl.child(stsz)
	stbl.child(stco)

	minf := &boxWriter{typ: "minf"}
	smhd := &boxWriter{typ: "smhd"}
	smhd.writeRaw(fullBox(0, 0))
	smhd.writeRaw(make([]byte, 4)) // balance
	minf.child(smhd)
	dinf := &boxWriter{typ: "dinf"}
	dref := &boxWriter{typ: "dref"}
	dref.writeRaw(fullBox(0, 0))
	_ = binary.Write(&dref.body, binary.BigEndian, uint32(1))
	url := &boxWriter{typ: "url "}
	url.writeRaw(fullBox(0, 1)) // self-contained
	dref.child(url)
	dinf.child(dref)
	minf.child(dinf)
	minf.child(stbl)

	mdia := &boxWriter{typ: "mdia"}
	mdia.child(mdhd)
	mdia.child(hdlr)
	mdia.child(minf)

	trak := &boxWriter{typ: "trak"}
	trak.child(tkhd)
	trak.child(mdia)

	moov := &boxWriter{typ: "moov"}
	moov.child(mvhd)
	moov.child(trak)

	// Assemble ftyp+moov in memory so the stco chunk offset can be patched
	// before the bytes ever touch the output seeker.
	ftypBytes := ftyp.bytes()
	moovBytes := moov.bytes()

	// ---- mdat ----
	mdat := &boxWriter{typ: "mdat"}
	for _, p := range spec.Payloads {
		mdat.writeRaw(p)
	}
	mdatBytes := mdat.bytes()
	chunkOffset := uint32(len(ftypBytes) + len(moovBytes) + 8)

	// Patch the stco chunk offset directly inside the serialized moov bytes.
	// stcoOffsetPlaceholder is the offset of the first chunk entry relative
	// to the stco payload (after full-box header + entry count).
	patched, perr := patchStcoOffset(moovBytes, chunkOffset)
	if perr != nil {
		return perr
	}

	if _, err := w.Write(ftypBytes); err != nil {
		return err
	}
	if _, err := w.Write(patched); err != nil {
		return err
	}
	if _, err := w.Write(mdatBytes); err != nil {
		return err
	}
	return nil
}

// patchStcoOffset locates the unique stco box inside a serialized moov blob
// and overwrites its single chunk offset entry.
func patchStcoOffset(moov []byte, offset uint32) ([]byte, error) {
	idx := bytes.Index(moov, []byte("stco"))
	if idx < 0 {
		return nil, model.NewError(model.CatMalformedMedia, "", "stco box not found")
	}
	// idx points at the type field; the box payload starts 4 bytes after it.
	// payload layout: version/flags (4), entry_count (4), chunk_offset (4),
	// so the single chunk entry sits 12 bytes after the type field.
	entryPos := idx + 12
	if entryPos+4 > len(moov) {
		return nil, model.NewError(model.CatMalformedMedia, "", "stco entry out of bounds")
	}
	binary.BigEndian.PutUint32(moov[entryPos:entryPos+4], offset)
	return moov, nil
}

type sttsEntry struct{ count, delta uint32 }

func sttsEntries(deltas []uint32) []sttsEntry {
	var out []sttsEntry
	for _, d := range deltas {
		if len(out) > 0 && out[len(out)-1].delta == d {
			out[len(out)-1].count++
		} else {
			out = append(out, sttsEntry{count: 1, delta: d})
		}
	}
	return out
}

// WriteMP4File is a file convenience wrapper around WriteMP4.
func WriteMP4File(path string, spec WriteSpec) error {
	f, err := os.Create(path)
	if err != nil {
		return model.NewError(model.CatMalformedMedia, path, err.Error())
	}
	defer f.Close()
	return WriteMP4(f, spec)
}
