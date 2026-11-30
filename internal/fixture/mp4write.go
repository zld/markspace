package fixture

import (
	"bytes"
	"encoding/binary"

	"github.com/abema/go-mp4"
)

// The fixture writer emits its small set of boxes through go-mp4's Marshal
// so that the generated inputs exercise the same box definitions the parser
// reads. Boxes go-mp4 does not model (the synthetic chnl child) fall back to
// a hand-written encoder.

// marshalBox encodes one go-mp4 box. go-mp4's Marshal writes the box
// payload only, so the 8-byte header is prepended here.
func marshalBox(box mp4.IImmutableBox) []byte {
	var buf bytes.Buffer
	if _, err := mp4.Marshal(&buf, box, mp4.Context{}); err != nil {
		return nil
	}
	return rawBox(box.GetType().String(), buf.Bytes())
}

// container builds a container box with the given children.
func container(typ string, children ...[]byte) []byte {
	payload := join(children...)
	return rawBox(typ, payload)
}

// rawBox writes a box header and payload directly.
func rawBox(typ string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b[:4], uint32(len(b)))
	copy(b[4:8], typ)
	copy(b[8:], payload)
	return b
}

// fullBoxPayload encodes a full-box header plus a raw payload.
func fullBoxPayload(version uint8, flags uint32, payload []byte) []byte {
	p := make([]byte, 4+len(payload))
	p[0] = version
	p[1] = byte(flags >> 16)
	p[2] = byte(flags >> 8)
	p[3] = byte(flags)
	copy(p[4:], payload)
	return p
}

// mfhdBox encodes an mfhd through go-mp4.
func mfhdBox(seq uint32) []byte {
	box := &mp4.Mfhd{}
	box.SequenceNumber = seq
	return marshalBox(box)
}

// tfdtBox encodes a version-1 tfdt through go-mp4.
func tfdtBox(base uint64) []byte {
	box := &mp4.Tfdt{}
	box.SetVersion(1)
	box.BaseMediaDecodeTimeV1 = base
	return marshalBox(box)
}

// tfhdBox encodes a tfhd carrying default sample flags through go-mp4.
func tfhdBox(trackID, flags uint32) []byte {
	box := &mp4.Tfhd{}
	box.SetFlags(0x000020)
	box.TrackID = trackID
	box.DefaultSampleFlags = flags
	return marshalBox(box)
}

// trunBox encodes a trun with explicit per-sample fields through go-mp4.
func trunBox(entries []mp4.TrunEntry) []byte {
	box := &mp4.Trun{}
	box.SetVersion(1)
	box.SetFlags(0x000f01)
	box.SampleCount = uint32(len(entries))
	box.Entries = entries
	return marshalBox(box)
}

// setTrunDataOffset rewrites the data_offset field in an encoded trun. The
// field follows the full-box header and sample_count.
func setTrunDataOffset(trun []byte, dataOffset int32) []byte {
	binary.BigEndian.PutUint32(trun[16:20], uint32(dataOffset))
	return trun
}

func join(parts ...[]byte) []byte {
	var b bytes.Buffer
	for _, p := range parts {
		b.Write(p)
	}
	return b.Bytes()
}
