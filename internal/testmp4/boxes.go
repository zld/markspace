package testmp4

import (
	"encoding/binary"
	"errors"
)

// MasterTimescaleForTest is the mvhd timescale emitted by fixtures.
const MasterTimescaleForTest uint32 = 1000

func (b *Builder) buildMoov(plans []trackPlan) ([]byte, error) {
	mvhd := buildMvhd(plans)
	var traks []byte
	for i := range plans {
		trak, trakLocalPatch, err := b.buildTrak(i+1, &plans[i])
		if err != nil {
			return nil, err
		}
		// Convert trak-local patch position into a moov-relative one:
		// mvhd then previously built traks precede this trak.
		plans[i].offsetPatchAt = len(mvhd) + len(traks) + trakLocalPatch
		traks = append(traks, trak...)
	}
	moovBody := append(append([]byte{}, mvhd...), traks...)
	if len(b.metadataPayload) > 0 {
		meta := box("udta", box("meta", append(fullHeader(0, 0), b.metadataPayload...)))
		moovBody = append(moovBody, meta...)
	}
	return box("moov", moovBody), nil
}

// buildTrak assembles a valid trak/tkhd/mdia(mdhd,hdlr,minf/stbl)
// hierarchy and returns the trak-local byte offset of the stco entry.
func (b *Builder) buildTrak(trackID int, p *trackPlan) ([]byte, int, error) {
	stbl, stblLocalPatch, err := buildStbl(p)
	if err != nil {
		return nil, 0, err
	}
	minf := box("minf", append(mediaHeader(p.spec.Handler), stbl...))
	mdhd := buildMdhd(p.spec.Timescale, p.duration)
	hdlr := buildHdlr(p.spec.Handler)
	mdiaInner := make([]byte, 0, len(mdhd)+len(hdlr)+len(minf))
	mdiaInner = append(mdiaInner, mdhd...)
	mdiaInner = append(mdiaInner, hdlr...)
	mdiaInner = append(mdiaInner, minf...)
	mdia := box("mdia", mdiaInner)

	tkhd := buildTkhd(uint32(trackID), p.duration)
	trakInner := make([]byte, 0, len(tkhd)+len(mdia))
	trakInner = append(trakInner, tkhd...)
	trakInner = append(trakInner, mdia...)
	trak := box("trak", trakInner)

	// stbl sits at the end of minf inside mdia inside trak; derive its
	// start from the known suffix lengths instead of hard-coding.
	stblStart := len(trak) - len(stbl)
	patchAt := stblStart + stblLocalPatch
	return trak, patchAt, nil
}

func mediaHeader(handler string) []byte {
	if handler == "soun" {
		// smhd v0: full header + balance(2) + reserved(2)
		return box("smhd", make([]byte, 4+4))
	}
	// vmhd v0: full header + graphicsmode(2) + opcolor(6)
	return box("vmhd", make([]byte, 4+8))
}

func buildMvhd(plans []trackPlan) []byte {
	// mvhd v0: 4-byte full-box header + 96 bytes of version-0 fields.
	body := make([]byte, 4+96)
	binary.BigEndian.PutUint32(body[12+4:16+4], MasterTimescaleForTest)
	var maxDur uint64
	for _, p := range plans {
		d := p.duration * uint64(MasterTimescaleForTest) / uint64(p.spec.Timescale)
		if d > maxDur {
			maxDur = d
		}
	}
	binary.BigEndian.PutUint32(body[16+4:20+4], uint32(maxDur))
	binary.BigEndian.PutUint32(body[20+4:24+4], 0x00010000) // rate 1.0
	body[24+4] = 0x01                                       // volume
	binary.BigEndian.PutUint32(body[92+4:96+4], uint32(len(plans))+1)
	return box("mvhd", body)
}

func buildTkhd(trackID uint32, duration uint64) []byte {
	// tkhd v0: 4-byte full header + 80 bytes of fields.
	body := make([]byte, 4+80)
	// Field offsets relative to the full-box payload (after 4 bytes):
	// creation(0) modification(4) track_id(12) ... duration(24).
	binary.BigEndian.PutUint32(body[4+12:4+16], trackID)
	binary.BigEndian.PutUint32(body[4+24:4+28], uint32(duration))
	return box("tkhd", body)
}

func buildMdhd(timescale uint32, duration uint64) []byte {
	// mdhd v0: 4-byte full header + 20 bytes of fields.
	body := make([]byte, 4+20)
	binary.BigEndian.PutUint32(body[4+8:4+12], timescale)
	binary.BigEndian.PutUint32(body[4+12:4+16], uint32(duration))
	return box("mdhd", body)
}

func buildHdlr(handler string) []byte {
	nameBytes := []byte(handler + "-handler\x00")
	// hdlr: 4-byte full header + predefined(4) + handler_type(4) +
	// reserved(12) + name.
	body := make([]byte, 4+24+len(nameBytes))
	// Field offsets after the 4-byte full header:
	// pre_defined(0) handler_type(4) reserved(8..20) name(20).
	copy(body[4+4:4+8], handler)
	copy(body[4+20:], nameBytes)
	return box("hdlr", body)
}

// buildStbl emits stsd/stts/stsc/stsz/stco in fixed order and reports
// the stbl-local byte offset of the single stco entry value.
func buildStbl(p *trackPlan) ([]byte, int, error) {
	n := len(p.spec.Deltas)
	if n == 0 {
		return nil, 0, errors.New("testmp4: track has no samples")
	}
	// stsd: one generic sample entry (avc1/mp4a), enough for probe.
	entry := make([]byte, 78)
	entryType := "avc1"
	if p.spec.Handler == "soun" {
		entryType = "mp4a"
	}
	copy(entry[0:4], entryType)
	stsdHead := append(fullHeader(0, 0), 0, 0, 0, 1)
	stsd := box("stsd", append(stsdHead, entry...))

	// stts: one run per sample, fully explicit.
	sttsBody := fullHeader(0, 0)
	cnt := make([]byte, 4)
	binary.BigEndian.PutUint32(cnt, uint32(n))
	sttsBody = append(sttsBody, cnt...)
	for _, d := range p.spec.Deltas {
		buf := make([]byte, 8)
		binary.BigEndian.PutUint32(buf[0:4], 1)
		binary.BigEndian.PutUint32(buf[4:8], d)
		sttsBody = append(sttsBody, buf...)
	}
	stts := box("stts", sttsBody)

	// stsc: one chunk containing every sample.
	stscBody := fullHeader(0, 0)
	buf := make([]byte, 16)
	binary.BigEndian.PutUint32(buf[0:4], 1)          // entry count
	binary.BigEndian.PutUint32(buf[4:8], 1)          // first chunk
	binary.BigEndian.PutUint32(buf[8:12], uint32(n)) // samples per chunk
	binary.BigEndian.PutUint32(buf[12:16], 1)        // sample description index
	stsc := box("stsc", append(stscBody, buf...))

	// stsz: full header(4) + sample_size(4) + sample_count(4) + entries.
	stszBody := make([]byte, 12)
	binary.BigEndian.PutUint32(stszBody[8:12], uint32(n))
	for _, s := range p.spec.Sizes {
		sb := make([]byte, 4)
		binary.BigEndian.PutUint32(sb, s)
		stszBody = append(stszBody, sb...)
	}
	stsz := box("stsz", stszBody)

	// stco with placeholder zero offset; the builder patches it once
	// the mdat position is known.
	stcoBody := fullHeader(0, 0)
	cnt2 := make([]byte, 4)
	binary.BigEndian.PutUint32(cnt2, 1)
	stcoBody = append(stcoBody, cnt2...)
	patchLocal := len(stcoBody)
	stcoBody = append(stcoBody, 0, 0, 0, 0)
	stco := box("stco", stcoBody)

	inner := make([]byte, 0, len(stsd)+len(stts)+len(stsc)+len(stsz)+len(stco))
	inner = append(inner, stsd...)
	inner = append(inner, stts...)
	inner = append(inner, stsc...)
	inner = append(inner, stsz...)
	inner = append(inner, stco...)
	stbl := box("stbl", inner)
	// The stco entry is the final four bytes of stbl; patchLocal is the
	// entry's position within the stco body, add the 8-byte stco header
	// and the sizes of all preceding stbl child boxes.
	stcoStart := len(stbl) - len(stco)
	return stbl, stcoStart + 8 + patchLocal, nil
}
