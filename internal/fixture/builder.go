// Package fixture generates self-contained CMAF-style MP4 segments for
// tests and the continuity self-test. No external media is required: the
// builder emits the minimal ftyp/moof/mdat box set with real tfdt, mfhd
// and trun FullBox payloads that the probe package can parse.
package fixture

import (
	"bytes"
	"encoding/binary"
)

// Spec describes one generated segment.
type Spec struct {
	SequenceNumber uint32
	TrackID        uint32
	BaseMediaTime  uint64 // tfdt v1 (64-bit) base media decode time
	Timescale      uint32
	// SampleDurations are the actual per-sample trun deltas. Distinct
	// values produce a VFR segment.
	SampleDurations []uint32
	// Payload is the mdat content; leaving it nil uses deterministic filler.
	Payload []byte
	// ExtraTopBoxes are appended after the standard boxes to exercise
	// packaging-only changes (free/skip boxes etc.).
	ExtraTopBoxes [][]byte
}

// Box builds a plain MP4 box (8-byte small header).
func Box(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(8+len(payload)))
	copy(out[4:8], []byte(typ))
	copy(out[8:], payload)
	return out
}

// fullBox builds a version/flags FullBox payload wrapper.
func fullBox(version uint8, flags uint32, body []byte) []byte {
	hdr := []byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}
	return append(hdr, body...)
}

func mfhd(seq uint32) []byte {
	body := make([]byte, 4)
	binary.BigEndian.PutUint32(body, seq)
	return Box("mfhd", fullBox(0, 0, body))
}

func tfhd(trackID uint32, defaultDuration uint32) []byte {
	body := make([]byte, 8)
	binary.BigEndian.PutUint32(body[0:4], trackID)
	binary.BigEndian.PutUint32(body[4:8], defaultDuration)
	// flag 0x000008 = default-sample-duration present
	return Box("tfhd", fullBox(0, 0x000008, body))
}

func tfdt(base uint64) []byte {
	body := make([]byte, 8)
	binary.BigEndian.PutUint64(body, base)
	return Box("tfdt", fullBox(1, 0, body))
}

// trun emits sample durations with flag 0x000100 (sample-duration present).
func trun(durations []uint32) []byte {
	body := make([]byte, 4, 4+4*len(durations))
	binary.BigEndian.PutUint32(body, uint32(len(durations)))
	for _, d := range durations {
		buf := make([]byte, 4)
		binary.BigEndian.PutUint32(buf, d)
		body = append(body, buf...)
	}
	return Box("trun", fullBox(0, 0x000100, body))
}

// mdhd carries the media timescale used by the probe for ms conversion.
func mdhd(timescale uint32) []byte {
	body := make([]byte, 20)
	binary.BigEndian.PutUint32(body[0:4], 0)  // creation
	binary.BigEndian.PutUint32(body[4:8], 0)  // modification
	binary.BigEndian.PutUint32(body[8:12], timescale)
	binary.BigEndian.PutUint32(body[12:16], 0) // duration
	// language (und) + pre-defined
	body[16], body[17], body[18] = 0x55, 0xC4, 0
	return Box("mdhd", fullBox(0, 0, body))
}

// Build renders a complete CMAF fragment for spec.
func Build(spec Spec) []byte {
	var b bytes.Buffer
	b.Write(Box("ftyp", append([]byte("iso5"), []byte{0, 0, 0, 1, 'i', 's', 'o', '5', 'd', 'a', 's', 'h'}...)))

	// moov/trak/mdia/mdhd exposes the declared media timescale
	if spec.Timescale != 0 {
		mdia := Box("mdia", mdhd(spec.Timescale))
		trak := Box("trak", mdia)
		b.Write(Box("moov", trak))
	}

	defaultDur := uint32(0)
	if len(spec.SampleDurations) > 0 {
		defaultDur = spec.SampleDurations[0]
	}
	traf := bytes.NewBuffer(nil)
	traf.Write(tfhd(spec.TrackID, defaultDur))
	traf.Write(tfdt(spec.BaseMediaTime))
	traf.Write(trun(spec.SampleDurations))

	moofBody := bytes.NewBuffer(nil)
	moofBody.Write(mfhd(spec.SequenceNumber))
	moofBody.Write(Box("traf", traf.Bytes()))
	b.Write(Box("moof", moofBody.Bytes()))

	payload := spec.Payload
	if payload == nil {
		payload = deterministicPayload(spec)
	}
	b.Write(Box("mdat", payload))
	for _, extra := range spec.ExtraTopBoxes {
		b.Write(extra)
	}
	return b.Bytes()
}

// deterministicPayload derives stable mdat bytes from the timing spec so
// equal specs yield identical payload hashes and changed samples change it.
func deterministicPayload(spec Spec) []byte {
	var sum uint32
	for _, d := range spec.SampleDurations {
		sum += d
	}
	size := 32
	out := make([]byte, size)
	for i := range out {
		out[i] = byte(uint32(i)*7 + sum + uint32(spec.BaseMediaTime&0xff))
	}
	return out
}

// TruncateHeader cuts the segment inside the first box header, producing
// a truncated-input fault at the original byte offset.
func TruncateHeader(seg []byte) []byte {
	if len(seg) <= 4 {
		return seg
	}
	return seg[:4]
}

// CorruptBoxSize overwrites the first top-level box's declared size so it
// overruns the file. The returned offset is the original byte position of
// the corrupted size field.
func CorruptBoxSize(seg []byte) ([]byte, int64) {
	out := append([]byte(nil), seg...)
	if len(out) < 8 {
		return out, 0
	}
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out))+1000)
	return out, 0
}

// RemuxOnly changes packaging structure while preserving every mdat
// payload byte: a 'free' box with inert padding is appended.
func RemuxOnly(seg []byte) []byte {
	free := Box("free", []byte{0xAA, 0xBB, 0xCC, 0xDD})
	return append(append([]byte(nil), seg...), free...)
}
