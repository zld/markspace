package mp4

import "encoding/binary"

// Box builds one MP4 box (32-bit size + four-cc + payload). The fixture
// format only needs the small header form.
func Box(cc string, payload []byte) []byte {
	if len(cc) != 4 {
		panic("box type must be 4 bytes: " + cc)
	}
	out := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(8+len(payload)))
	copy(out[4:8], cc)
	return append(out, payload...)
}

// Container builds a box whose payload is the concatenation of child boxes.
func Container(cc string, children ...[]byte) []byte {
	var payload []byte
	for _, c := range children {
		payload = append(payload, c...)
	}
	return Box(cc, payload)
}

// FullBoxPrefix is the version(1)+flags(3) header of an ISO full box.
func FullBoxPrefix(version uint8, flags uint32) []byte {
	return []byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}
}

func u16(v uint16) []byte { b := make([]byte, 2); binary.BigEndian.PutUint16(b, v); return b }
func u32(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }

// Tkhd builds a version-0 tkhd with the given track id, duration, fixed-point
// dimensions and 3x3 transform matrix.
func Tkhd(trackID, duration, widthFP, heightFP uint32, matrix [9]int32) []byte {
	p := FullBoxPrefix(0, 0x000007)   // track enabled | in movie | in preview
	p = append(p, make([]byte, 8)...) // creation/modification time
	p = append(p, u32(trackID)...)
	p = append(p, make([]byte, 4)...)
	p = append(p, u32(duration)...)
	p = append(p, make([]byte, 8)...) // reserved
	p = append(p, []byte{0, 0}...)    // layer
	p = append(p, []byte{0, 0}...)    // alternate group
	p = append(p, []byte{0, 0}...)    // volume
	p = append(p, []byte{0, 0}...)    // reserved
	for _, v := range matrix {
		p = append(p, u32(uint32(v))...)
	}
	p = append(p, u32(widthFP)...)
	p = append(p, u32(heightFP)...)
	return Box("tkhd", p)
}

// Mdhd builds a version-0 mdhd.
func Mdhd(timescale, duration uint32) []byte {
	p := FullBoxPrefix(0, 0)
	p = append(p, make([]byte, 8)...) // creation/modification time
	p = append(p, u32(timescale)...)
	p = append(p, u32(duration)...)
	p = append(p, 0x55, 0xc4, 0x00, 0x00) // language 'und' + pre-defined
	return Box("mdhd", p)
}

// Hdlr builds an hdlr for "vide" or "soun".
func Hdlr(handler string) []byte {
	p := FullBoxPrefix(0, 0)
	p = append(p, make([]byte, 4)...) // pre-defined
	p = append(p, []byte(handler)...)
	p = append(p, make([]byte, 12)...) // reserved
	p = append(p, 0)                   // empty name (null string)
	return Box("hdlr", p)
}

// Colr builds an nclx colour box matching go-mp4's Colr layout.
func Colr(primaries, transfer, matrix uint16, fullRange bool) []byte {
	p := []byte("nclx")
	p = append(p, u16(primaries)...)
	p = append(p, u16(transfer)...)
	p = append(p, u16(matrix)...)
	flag := byte(0)
	if fullRange {
		flag = 0x80
	}
	p = append(p, flag, 0) // full-range flag bit + 7 reserved bits
	return Box("colr", p)
}

// Crp0 builds the fixture-only crop box: x, y, width, height.
func Crp0(x, y, width, height uint32) []byte {
	return Box("crp0", append(append(append(u32(x), u32(y)...), u32(width)...), u32(height)...))
}

// IdentityMatrix is the 16.16 fixed-point identity transform.
func IdentityMatrix() [9]int32 {
	return [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}
}

// RotationMatrix returns the transform for a cardinal rotation.
func RotationMatrix(deg int) [9]int32 {
	const one = 0x00010000
	switch deg {
	case 90:
		return [9]int32{0, one, 0, -one, 0, 0, 0, 0, 0x40000000}
	case 180:
		return [9]int32{-one, 0, 0, 0, -one, 0, 0, 0, 0x40000000}
	case 270:
		return [9]int32{0, -one, 0, one, 0, 0, 0, 0, 0x40000000}
	default:
		return IdentityMatrix()
	}
}

// TrakSpec describes one track for BuildMoov.
type TrakSpec struct {
	ID        uint32
	Timescale uint32
	Duration  uint32
	Width     uint32 // pixels; converted to 16.16
	Height    uint32
	Rotation  int
	Audio     bool
	Crop      *[4]uint32 // x, y, width, height
	Colors    [][4]any   // primaries, transfer, matrix, fullRange
}

// BuildFile assembles a complete fixture MP4 from track specs.
func BuildFile(tracks []TrakSpec) []byte {
	var traks []byte
	for _, ts := range tracks {
		matrix := RotationMatrix(ts.Rotation)
		hdlr := "vide"
		if ts.Audio {
			hdlr = "soun"
		}
		var stblChildren []byte
		for _, c := range ts.Colors {
			fr, _ := c[3].(bool)
			stblChildren = append(stblChildren, Colr(uint16(c[0].(int)), uint16(c[1].(int)), uint16(c[2].(int)), fr)...)
		}
		if ts.Crop != nil {
			stblChildren = append(stblChildren, Crp0(ts.Crop[0], ts.Crop[1], ts.Crop[2], ts.Crop[3])...)
		}
		stbl := Container("stbl", stblChildren)
		minf := Container("minf", stbl)
		mdia := Container("mdia", Mdhd(ts.Timescale, ts.Duration), Hdlr(hdlr), minf)
		trak := Container("trak",
			Tkhd(ts.ID, ts.Duration, ts.Width<<16, ts.Height<<16, matrix), mdia)
		traks = append(traks, trak...)
	}
	moov := Container("moov", traks)
	ftyp := Box("ftyp", append(append([]byte("isom"), 0, 0, 0, 0), []byte("isom")...))
	return append(ftyp, moov...)
}
