// Package fixture generates the self-contained byte streams used by the
// rebuild command. All fixtures are produced in memory from fixed seeds so
// repeated runs are byte-identical and the SHA-256 summaries stay stable.
package fixture

import (
	"encoding/binary"

	"mediatrace/internal/ingest"
)

// Bundle is one generated scenario: every input stream plus the expected
// counts the validation and acceptance steps assert against.
type Bundle struct {
	Name        string
	MXF         []byte
	MP4         []byte
	Events      []byte
	RTP         []byte
	WantItems   int
	WantMissing int
	WantDupes   int
	// ColorConflict is true when MXF and MP4 carry disagreeing color
	// descriptions; delivery then requires an explicit color policy.
	ColorConflict bool
	// DamageExpected marks streams containing recoverable corruption.
	DamageExpected bool
}

const (
	itemCount   = 12
	baseTickMXF = 1000
	tickStep    = 480 // 10ms at 48kHz
)

// Build returns the named fixture. Unknown names yield nil.
func Build(name string) *Bundle {
	switch name {
	case "normal":
		return buildNormal()
	case "damaged":
		return buildDamaged()
	case "boundary":
		return buildBoundary()
	case "recovery":
		return buildRecovery()
	default:
		return nil
	}
}

// Names lists every built-in fixture.
func Names() []string {
	return []string{"normal", "damaged", "boundary", "recovery"}
}

func mxfHeader(timescale uint32, epoch uint64) []byte {
	p := make([]byte, 12)
	binary.BigEndian.PutUint32(p[0:4], timescale)
	binary.BigEndian.PutUint64(p[4:12], epoch)
	return klv(ingest.KeyMXFHeader, p)
}

func mxfTrack(w, h uint32) []byte {
	p := make([]byte, 8)
	binary.BigEndian.PutUint32(p[0:4], w)
	binary.BigEndian.PutUint32(p[4:8], h)
	return klv(ingest.KeyMXFTrack, p)
}

func mxfItem(id uint32, tick, dur uint64, n uint32) []byte {
	p := make([]byte, 24)
	binary.BigEndian.PutUint32(p[0:4], id)
	binary.BigEndian.PutUint64(p[4:12], tick)
	binary.BigEndian.PutUint64(p[12:20], dur)
	binary.BigEndian.PutUint32(p[20:24], n)
	return klv(ingest.KeyMXFItem, p)
}

func mxfTransform(raw uint32) []byte {
	return klv(ingest.KeyMXFTransform, beU32(raw))
}

func mxfCrop(l, t, r, b int32) []byte {
	p := make([]byte, 16)
	for i, v := range []int32{l, t, r, b} {
		binary.BigEndian.PutUint32(p[i*4:], uint32(v))
	}
	return klv(ingest.KeyMXFCrop, p)
}

func mxfColor(cp, tc, mc uint16, full byte) []byte {
	p := make([]byte, 7)
	binary.BigEndian.PutUint16(p[0:2], cp)
	binary.BigEndian.PutUint16(p[2:4], tc)
	binary.BigEndian.PutUint16(p[4:6], mc)
	p[6] = full
	return klv(ingest.KeyMXFColor, p)
}

func klv(key [16]byte, payload []byte) []byte {
	out := append([]byte{}, key[:]...)
	out = append(out, ingest.EncodeBER(int64(len(payload)))...)
	return append(out, payload...)
}

func beU32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}
