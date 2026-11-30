// Package fixture synthesizes MP4/MOV test media with deterministic payloads
// and the timing pathologies the pipeline must isolate.
package fixture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
)

// Opts describes one fixture file.
type Opts struct {
	// Timescale is the media timescale in ticks per second.
	Timescale uint32
	// Durations are per-sample durations in ticks.
	Durations []uint32
	// PTSSkew is added to each sample's PTS via ctts (may be negative).
	PTSSkew []int32
	// WrapBase is the starting decode timestamp. When Wrap is set, timestamps
	// are written modulo 2^32, producing a genuine wrap.
	WrapBase uint32
	Wrap     bool
	// Backward makes one raw timestamp step backward. The step index is
	// BackwardAt.
	Backward   bool
	BackwardAt int
	// BackwardDelta is subtracted from timestamps from BackwardAt onward.
	BackwardDelta uint32
	// Fragmented writes moof/mdat fragments instead of a single mdat/stbl.
	Fragmented bool
	// FastStart writes moov before mdat.
	FastStart bool
	// InterleavePads adds free boxes between chunks so a remux relocates
	// media without changing payload bytes.
	InterleavePads bool
	// Duration and Count, when Count > 0, synthesize Durations as Count copies
	// of Duration ticks, overriding any explicit Durations.
	Duration uint32
	Count    int
	// TotalPayloadBytes, when >0, distributes exactly this many payload bytes
	// across samples so the fixture's media bitrate is controlled.
	TotalPayloadBytes int64
	// Payload overrides the generated sample bodies.
	Payload [][]byte
	// TruncateAt, when >0, cuts the final file to this many bytes.
	TruncateAt int64
}

// PayloadFor produces deterministic, incompressible-enough sample bytes.
func PayloadFor(track uint32, index int, size int) []byte {
	b := make([]byte, size)
	var x uint32 = 0x9e3779b9 ^ (track * 2654435761) ^ (uint32(index+1) * 40503)
	for i := range b {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b[i] = byte(x)
	}
	return b
}

// Write renders opts to path, creating parent directories.
func Write(path string, opts Opts) error {
	data, err := Render(opts)
	if err != nil {
		return err
	}
	if opts.TruncateAt > 0 && int64(len(data)) > opts.TruncateAt {
		data = data[:opts.TruncateAt]
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// box assembles a box from a payload.
func box(typ string, payload ...[]byte) []byte {
	var body bytes.Buffer
	for _, p := range payload {
		body.Write(p)
	}
	var out bytes.Buffer
	size := 8 + body.Len()
	putU32(&out, uint32(size))
	out.WriteString(typ)
	out.Write(body.Bytes())
	return out.Bytes()
}

func fullBox(typ string, version byte, flags uint32, payload ...[]byte) []byte {
	vf := []byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}
	return box(typ, append([][]byte{vf}, payload...)...)
}

func putU32(w *bytes.Buffer, v uint32) { _ = binary.Write(w, binary.BigEndian, v) }
func putU64(w *bytes.Buffer, v uint64) { _ = binary.Write(w, binary.BigEndian, v) }
func putU16(w *bytes.Buffer, v uint16) { _ = binary.Write(w, binary.BigEndian, v) }

func u32(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
func u64(v uint64) []byte { b := make([]byte, 8); binary.BigEndian.PutUint64(b, v); return b }
func u16(v uint16) []byte { b := make([]byte, 2); binary.BigEndian.PutUint16(b, v); return b }

var matrix = []uint32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}

func mvhd(timescale uint32, duration uint64) []byte {
	var b bytes.Buffer
	b.Write(u64(0)) // creation
	b.Write(u64(0)) // modification
	b.Write(u32(timescale))
	b.Write(u64(duration))
	b.Write(u32(0x00010000)) // rate
	b.Write(u16(0x0100))     // volume
	b.Write([]byte{0, 0})
	b.Write(u32(0))
	b.Write(u32(0))
	for _, m := range matrix {
		b.Write(u32(m))
	}
	for i := 0; i < 6; i++ {
		b.Write(u32(0))
	}
	b.Write(u32(2)) // next track id
	return fullBox("mvhd", 1, 0, b.Bytes())
}

func tkhd(id uint32, duration uint64) []byte {
	var b bytes.Buffer
	b.Write(u64(0))
	b.Write(u64(0))
	b.Write(u32(id))
	b.Write(u32(0))
	b.Write(u64(duration))
	b.Write(u32(0))
	b.Write(u32(0))
	b.Write(u16(0)) // layer
	b.Write(u16(0)) // alternate group
	b.Write(u16(0)) // volume
	b.Write(u16(0))
	for _, m := range matrix {
		b.Write(u32(m))
	}
	b.Write(u32(0)) // width
	b.Write(u32(0)) // height
	return fullBox("tkhd", 1, 3, b.Bytes())
}

func mdhd(timescale uint32, duration uint64) []byte {
	var b bytes.Buffer
	b.Write(u64(0))
	b.Write(u64(0))
	b.Write(u32(timescale))
	b.Write(u64(duration))
	b.Write(u16(0x55c4)) // language "und"
	b.Write(u16(0))
	return fullBox("mdhd", 1, 0, b.Bytes())
}

func hdlr(typ string) []byte {
	var b bytes.Buffer
	b.Write(u32(0))
	b.WriteString(typ)
	b.Write(u32(0))
	b.Write(u32(0))
	b.Write(u32(0))
	b.WriteString("handler\x00")
	return fullBox("hdlr", 0, 0, b.Bytes())
}

func emptySampleEntry(handler string) []byte {
	var b bytes.Buffer
	b.Write(make([]byte, 6))
	b.Write(u16(1)) // data reference index
	if handler == "vide" {
		b.Write(make([]byte, 16))
		b.Write(u16(320))
		b.Write(u16(240))
		b.Write(u32(0x00480000))
		b.Write(u32(0x00480000))
		b.Write(u32(0))
		b.Write(u16(1))
		b.Write(make([]byte, 32))
		b.Write(u16(0x0018))
		b.Write(u16(0xffff))
	}
	typ := "avc1"
	if handler == "soun" {
		typ = "mp4a"
	}
	return box(typ, b.Bytes())
}

func dinf() []byte {
	return box("dinf", fullBox("dref", 0, 0, u32(1), fullBox("url ", 0, 1)))
}

func stts(entries []uint32) []byte {
	var b bytes.Buffer
	b.Write(u32(uint32(len(entries) / 2)))
	for _, v := range entries {
		b.Write(u32(v))
	}
	return fullBox("stts", 0, 0, b.Bytes())
}

func ctts(entries []int32) []byte {
	var b bytes.Buffer
	b.Write(u32(uint32(len(entries) / 2)))
	for _, v := range entries {
		b.Write(u32(uint32(v)))
	}
	return fullBox("ctts", 1, 0, b.Bytes())
}

func stsz(sizes []uint32) []byte {
	var b bytes.Buffer
	b.Write(u32(0))
	b.Write(u32(uint32(len(sizes))))
	for _, s := range sizes {
		b.Write(u32(s))
	}
	return fullBox("stsz", 0, 0, b.Bytes())
}

func stsc(entries []uint32) []byte {
	var b bytes.Buffer
	b.Write(u32(uint32(len(entries) / 3)))
	for _, v := range entries {
		b.Write(u32(v))
	}
	return fullBox("stsc", 0, 0, b.Bytes())
}

func stco(offsets []uint32) []byte {
	var b bytes.Buffer
	b.Write(u32(uint32(len(offsets))))
	for _, v := range offsets {
		b.Write(u32(v))
	}
	return fullBox("stco", 0, 0, b.Bytes())
}

func stbl(handler string, durations []uint32, skew []int32, sizes []uint32, offsets []uint32) []byte {
	parts := [][]byte{
		fullBox("stsd", 0, 0, u32(1), emptySampleEntry(handler)),
	}
	// Compress durations into runs.
	var runs []uint32
	for i := 0; i < len(durations); {
		j := i
		for j < len(durations) && durations[j] == durations[i] {
			j++
		}
		runs = append(runs, uint32(j-i), durations[i])
		i = j
	}
	parts = append(parts, stts(runs))
	if len(skew) == len(durations) {
		nonzero := false
		for _, v := range skew {
			if v != 0 {
				nonzero = true
			}
		}
		if nonzero {
			var cr []int32
			for i := 0; i < len(skew); {
				j := i
				for j < len(skew) && skew[j] == skew[i] {
					j++
				}
				cr = append(cr, int32(j-i), skew[i])
				i = j
			}
			parts = append(parts, ctts(cr))
		}
	}
	parts = append(parts, stsz(sizes))
	if len(offsets) > 0 {
		parts = append(parts, stsc([]uint32{1, 1, 1}))
	}
	parts = append(parts, stco(offsets))
	return box("stbl", parts...)
}

func trak(id uint32, handler string, timescale uint32, durations []uint32, skew []int32, sizes []uint32, offsets []uint32, duration uint64) []byte {
	mdia := box("mdia", mdhd(timescale, duration), hdlr(handler), box("minf", dinf(), stbl(handler, durations, skew, sizes, offsets)))
	return box("trak", tkhd(id, duration), mdia)
}

// Render produces the full file bytes for opts.
func Render(opts Opts) ([]byte, error) {
	if opts.Timescale == 0 {
		opts.Timescale = 90000
	}
	if opts.Count > 0 && len(opts.Durations) == 0 {
		durs := make([]uint32, opts.Count)
		for i := range durs {
			durs[i] = opts.Duration
		}
		opts.Durations = durs
	}
	if len(opts.Durations) == 0 {
		return nil, fmt.Errorf("fixture: no durations")
	}
	n := len(opts.Durations)
	sizes := make([]uint32, n)
	var totalMedia uint64
	even := int64(0)
	remainder := int64(0)
	if opts.TotalPayloadBytes > 0 && opts.Payload == nil {
		even = opts.TotalPayloadBytes / int64(n)
		remainder = opts.TotalPayloadBytes % int64(n)
	}
	for i, d := range opts.Durations {
		totalMedia += uint64(d)
		switch {
		case opts.Payload != nil && i < len(opts.Payload):
			sizes[i] = uint32(len(opts.Payload[i]))
		case even > 0:
			sz := even
			if int64(i) < remainder {
				sz++
			}
			sizes[i] = uint32(sz)
		default:
			sizes[i] = uint32(160 + (i*37)%80)
		}
	}
	payload := make([][]byte, n)
	for i := range payload {
		switch {
		case opts.Payload != nil && i < len(opts.Payload):
			payload[i] = opts.Payload[i]
		default:
			payload[i] = PayloadFor(1, i, int(sizes[i]))
		}
	}

	if opts.Fragmented {
		return renderFragmented(opts, sizes, payload, totalMedia)
	}
	return renderStatic(opts, sizes, payload, totalMedia)
}

func renderStatic(opts Opts, sizes []uint32, payload [][]byte, totalMedia uint64) ([]byte, error) {
	const handler = "vide"
	n := len(payload)

	var pads [][]byte
	for i := 0; i < n; i++ {
		if opts.InterleavePads {
			pad := make([]byte, 256)
			for j := range pad {
				pad[j] = byte(0xA0 + i)
			}
			pads = append(pads, box("free", pad))
		} else {
			pads = append(pads, nil)
		}
	}

	ftyp := box("ftyp", []byte("isom"), u32(0x200), []byte("isomiso2avc1mp41"))
	buildMoov := func(offs []uint32) []byte {
		tr := trak(1, handler, opts.Timescale, opts.Durations, opts.PTSSkew, sizes, offs, totalMedia)
		return box("moov", mvhd(1000, totalMedia), tr)
	}
	moovSize := len(buildMoov(make([]uint32, n)))

	mdatStart := len(ftyp) + moovSize + 8 // mdat header
	if !opts.FastStart {
		mdatStart = len(ftyp) + 8
	}
	offsets := make([]uint32, n)
	cursor := mdatStart
	for i := 0; i < n; i++ {
		cursor += len(pads[i])
		offsets[i] = uint32(cursor)
		cursor += len(payload[i])
	}
	moov := buildMoov(offsets)
	if len(moov) != moovSize {
		return nil, fmt.Errorf("fixture: moov size changed between passes (%d vs %d)", len(moov), moovSize)
	}

	var body bytes.Buffer
	for i := 0; i < n; i++ {
		body.Write(pads[i])
		body.Write(payload[i])
	}
	mdat := box("mdat", body.Bytes())

	var out bytes.Buffer
	out.Write(ftyp)
	if opts.FastStart {
		out.Write(moov)
		out.Write(mdat)
	} else {
		out.Write(mdat)
		out.Write(moov)
	}
	return out.Bytes(), nil
}

func renderFragmented(opts Opts, sizes []uint32, payload [][]byte, totalMedia uint64) ([]byte, error) {
	ftyp := box("ftyp", []byte("iso5"), u32(0x200), []byte("iso5dash"))
	emptyStbl := box("stbl", fullBox("stsd", 0, 0, u32(1), emptySampleEntry("vide")),
		fullBox("stts", 0, 0, u32(0)), fullBox("stsz", 0, 0, u32(0), u32(0)),
		fullBox("stsc", 0, 0, u32(0)), fullBox("stco", 0, 0, u32(0)))
	mdia := box("mdia", mdhd(opts.Timescale, totalMedia), hdlr("vide"), box("minf", dinf(), emptyStbl))
	tr := box("trak", tkhd(1, totalMedia), mdia)
	trex := fullBox("trex", 0, 0, u32(1), u32(1), u32(opts.Durations[0]), u32(sizes[0]), u32(0))
	moov := box("moov", mvhd(1000, totalMedia), tr, box("mvex", trex))

	var out bytes.Buffer
	out.Write(ftyp)
	out.Write(moov)

	var raw uint32 = opts.WrapBase
	for i := 0; i < len(payload); i++ {
		if opts.Backward && i == opts.BackwardAt {
			raw -= opts.BackwardDelta
		}
		rawDt := raw
		var cto int32
		if i < len(opts.PTSSkew) {
			cto = opts.PTSSkew[i]
		}
		mfhd := fullBox("mfhd", 0, 0, u32(uint32(i+1)))
		tfhd := fullBox("tfhd", 0, 0x000038, u32(1), u32(opts.Durations[i]), u32(sizes[i]), u32(0x02000000))
		tfdt := fullBox("tfdt", 1, 0, u64(uint64(rawDt)))

		// trun carries data_offset (relative to the moof start), one sample.
		var tb bytes.Buffer
		tb.Write(u32(1))
		tb.Write(u32(0)) // placeholder data offset
		tb.Write(u32(opts.Durations[i]))
		tb.Write(u32(sizes[i]))
		tb.Write(u32(0x02000000))
		tb.Write(u32(uint32(cto)))
		skeletonTrun := fullBox("trun", 1, 0x000f01, tb.Bytes())
		moofSkeleton := box("moof", mfhd, box("traf", tfhd, tfdt, skeletonTrun))
		dataOffset := uint32(len(moofSkeleton) + 8)
		tb.Reset()
		tb.Write(u32(1))
		tb.Write(u32(dataOffset))
		tb.Write(u32(opts.Durations[i]))
		tb.Write(u32(sizes[i]))
		tb.Write(u32(0x02000000))
		tb.Write(u32(uint32(cto)))
		moof := box("moof", mfhd, box("traf", tfhd, tfdt, fullBox("trun", 1, 0x000f01, tb.Bytes())))
		if len(moof) != len(moofSkeleton) {
			return nil, fmt.Errorf("fixture: moof size drift")
		}
		out.Write(moof)
		out.Write(box("mdat", payload[i]))
		raw += opts.Durations[i]
	}
	return out.Bytes(), nil
}
