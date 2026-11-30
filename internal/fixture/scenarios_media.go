package fixture

import (
	"encoding/binary"

	"mediatrace/internal/ingest"
)

// rtpTick converts a 48kHz media tick to the 90kHz RTP clock.
func rtpTick(mediaTick uint64) uint32 {
	return uint32(mediaTick * 90000 / 48000)
}

// buildNormal is the clean reference scenario: 12 items, one RTP sequence gap
// (1 missing) and two duplicated event/RTP records (2 duplicates).
func buildNormal() *Bundle {
	b := &Bundle{Name: "normal", WantItems: 12, WantMissing: 1, WantDupes: 2}
	b.MXF = normalMXF(false)
	b.MP4 = normalMP4(false)
	b.Events = normalEvents(false)
	b.RTP = normalRTP(false)
	return b
}

// buildDamaged injects recoverable corruption into each stream while keeping
// the same 12-item logical timeline.
func buildDamaged() *Bundle {
	b := &Bundle{Name: "damaged", WantItems: 12, WantMissing: 1, WantDupes: 2, DamageExpected: true}
	b.MXF = damagedMXF()
	b.MP4 = damagedMP4()
	b.Events = damagedEvents()
	b.RTP = damagedRTP()
	return b
}

// buildBoundary keeps a valid timeline but gives MXF and MP4 conflicting color
// descriptions so delivery must stop unless a policy is supplied.
func buildBoundary() *Bundle {
	b := &Bundle{Name: "boundary", WantItems: 12, WantMissing: 1, WantDupes: 2, ColorConflict: true}
	b.MXF = normalMXF(true)
	b.MP4 = normalMP4(true)
	b.Events = normalEvents(false)
	b.RTP = normalRTP(false)
	return b
}

// buildRecovery uses inflated media items so the compact delivery profile
// exceeds a 120-byte budget; raising the budget to cover the same plan lets it
// pass independent validation. Logical timing stays identical to normal.
func buildRecovery() *Bundle {
	b := &Bundle{Name: "recovery", WantItems: 12, WantMissing: 1, WantDupes: 2}
	b.MXF = recoveryMXF()
	b.MP4 = recoveryMP4()
	b.Events = normalEvents(false)
	b.RTP = normalRTP(false)
	return b
}

// recoveryItemBytes is the per-item input size in the recovery scenario. It
// drives the planner's inflated delivery cost (see planner.RecoveryFactor):
// the compact plan costs 16 + 12*12 = 160 bytes, above a 120 budget but below
// a 200 budget, which is exactly the acceptance infeasible/feasible switch.
const recoveryItemBytes = uint32(60)

func recoveryMXF() []byte {
	var out []byte
	out = append(out, mxfHeader(48000, 0)...)
	out = append(out, mxfTrack(1920, 1080)...)
	out = append(out, mxfTransform(90)...)
	out = append(out, mxfCrop(0, 0, 1280, 720)...)
	out = append(out, mxfColor(9, 16, 9, 1)...)
	for id := uint32(1); id <= 6; id++ {
		tick := uint64(baseTickMXF + int(id-1)*tickStep)
		out = append(out, mxfItem(id, tick, 240, recoveryItemBytes)...)
	}
	return out
}

func recoveryMP4() []byte {
	identity := [9]int32{0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000}
	trak := ingest.WriteBox("trak", tkhd(identity, 1920<<16, 1080<<16))
	color := colr(9, 16, 9, true)
	clap := ingest.WriteBox("clap",
		be32(0), be32(0), be32(1280), be32(720),
		be32(1), be32(1), be32(1), be32(1))
	var items [][]byte
	for id := uint32(7); id <= 12; id++ {
		mediaTick := uint64(baseTickMXF + int(id-1)*tickStep)
		tick90k := rtpTick(mediaTick)
		items = append(items, ingest.WriteMtim(id, uint64(tick90k), 450, recoveryItemBytes))
	}
	mdia := ingest.WriteBox("mdia", mdhd(90000), trak)
	moov := ingest.WriteBox("moov", mdia, color, clap,
		ingest.WriteBox("udta", flatten(items)...))
	return append(ingest.WriteBox("ftyp", []byte("isom")), moov...)
}

// ---- MXF ------------------------------------------------------------------

func normalMXF(conflict bool) []byte {
	var out []byte
	out = append(out, mxfHeader(48000, 0)...)
	out = append(out, mxfTrack(1920, 1080)...)
	out = append(out, mxfTransform(90)...)
	out = append(out, mxfCrop(0, 0, 1280, 720)...)
	cp, tc, mc := uint16(9), uint16(16), uint16(9)
	if conflict {
		cp, tc, mc = 1, 1, 1
	}
	out = append(out, mxfColor(cp, tc, mc, 1)...)
	// First 6 items live in MXF, ticks on the 48kHz clock.
	for id := uint32(1); id <= 6; id++ {
		tick := uint64(baseTickMXF + int(id-1)*tickStep)
		out = append(out, mxfItem(id, tick, 240, 18+id)...)
	}
	return out
}

func damagedMXF() []byte {
	good := normalMXF(false)
	// Insert a KLV triplet with an overlong declared value, followed by a
	// valid item the parser must resync onto.
	bad := append(ingest.KeyMXFItem[:], ingest.EncodeBER(ingest.MaxKLVLength+1)...)
	tail := mxfItem(6, baseTickMXF+5*tickStep, 240, 24)
	// Replace the original last item region: header+track+transform+crop+color
	// occupy the prefix; keep items 1-5 and append damage + item 6.
	prefixLen := len(good) - len(mxfItem(6, baseTickMXF+5*tickStep, 240, 24))
	out := append([]byte{}, good[:prefixLen]...)
	out = append(out, bad...)
	out = append(out, tail...)
	return out
}

// ---- MP4 ------------------------------------------------------------------

func mdhd(ts uint32) []byte {
	body := make([]byte, 24)
	binary.BigEndian.PutUint32(body[12:16], ts)
	return ingest.WriteBox("mdhd", body)
}

func tkhd(matrix [9]int32, w, h uint32) []byte {
	body := make([]byte, 84)
	binary.BigEndian.PutUint32(body[12:16], 2)
	for i, v := range matrix {
		binary.BigEndian.PutUint32(body[40+i*4:], uint32(v))
	}
	binary.BigEndian.PutUint32(body[76:80], w)
	binary.BigEndian.PutUint32(body[80:84], h)
	return ingest.WriteBox("tkhd", body)
}

func colr(cp, tc, mc uint16, full bool) []byte {
	body := []byte{'n', 'c', 'l', 'x'}
	buf := make([]byte, 7)
	binary.BigEndian.PutUint16(buf[0:2], cp)
	binary.BigEndian.PutUint16(buf[2:4], tc)
	binary.BigEndian.PutUint16(buf[4:6], mc)
	if full {
		buf[6] = 0x80
	}
	return ingest.WriteBox("colr", append(body, buf...))
}

func normalMP4(conflict bool) []byte {
	identity := [9]int32{0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000}
	trak := ingest.WriteBox("trak", tkhd(identity, 1920<<16, 1080<<16))
	cp, tc, mc := uint16(9), uint16(16), uint16(9)
	if conflict {
		cp, tc, mc = 22, 1, 1
	}
	color := colr(cp, tc, mc, true) // full-range, matching the MXF description
	clap := ingest.WriteBox("clap",
		be32(0), be32(0), be32(1280), be32(720),
		be32(1), be32(1), be32(1), be32(1))
	var items [][]byte
	// Items 7-12 live in MP4, ticks on a 90kHz clock aligned to MXF timing.
	for id := uint32(7); id <= 12; id++ {
		mediaTick := uint64(baseTickMXF + int(id-1)*tickStep) // 48kHz tick
		tick90k := rtpTick(mediaTick)
		items = append(items, ingest.WriteMtim(id, uint64(tick90k), 450, 20+id))
	}
	mdia := ingest.WriteBox("mdia", mdhd(90000), trak)
	moov := ingest.WriteBox("moov", mdia, color, clap,
		ingest.WriteBox("udta", flatten(items)...))
	return append(ingest.WriteBox("ftyp", []byte("isom")), moov...)
}

func damagedMP4() []byte {
	good := normalMP4(false)
	// A box header with a non-printable type and bogus size, then a valid
	// free box the scanner resyncs onto. Logical timeline items are unchanged.
	bad := make([]byte, 12)
	binary.BigEndian.PutUint32(bad[0:4], 4096)
	copy(bad[4:8], []byte{0x00, 0x01, 0x02, 0x03})
	after := ingest.WriteBox("free", []byte("recoverable"))
	return append(append(good, bad...), after...)
}

func flatten(parts [][]byte) [][]byte { return parts }

func be32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}
