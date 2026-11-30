package fixture

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// Sidecar record tags, one byte each.
const (
	TagSubtitle = byte('S')
	TagChapter  = byte('C')
	TagID3      = byte('I')
	TagSEI      = byte('X')
)

// MetaRecord is one timed-metadata sidecar record.
type MetaRecord struct {
	Tag       byte
	ID        string
	StartTime int64 // target-track native ticks
	EndTime   int64 // zero for point events
	Payload   []byte
}

// EncodeMeta serializes records into the deterministic sidecar format:
//
//	tag(1) idLen(1) id(idLen) start(8BE) end(8BE) payloadLen(4BE) payload
//
// The on-disk offset of every record header is what ingest reports as the
// source byte offset.
func EncodeMeta(recs []MetaRecord) []byte {
	var buf bytes.Buffer
	for _, r := range recs {
		buf.WriteByte(r.Tag)
		buf.WriteByte(byte(len(r.ID)))
		buf.WriteString(r.ID)
		var tmp [8]byte
		binary.BigEndian.PutUint64(tmp[:], uint64(r.StartTime))
		buf.Write(tmp[:])
		binary.BigEndian.PutUint64(tmp[:], uint64(r.EndTime))
		buf.Write(tmp[:])
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(r.Payload)))
		buf.Write(l[:])
		buf.Write(r.Payload)
	}
	return buf.Bytes()
}

// BuildID3 emits a minimal valid ID3v2.3 tag with one TXXX frame so ingest
// has real ID3 synchronization bytes to parse.
func BuildID3(text string) []byte {
	frameBody := append([]byte{0x03, 0x00, 0x00, 0x00}, []byte("x\x00"+text)...)
	frame := append([]byte("TXXX"), make([]byte, 4)...)
	binary.BigEndian.PutUint32(frame[4:], uint32(len(frameBody)))
	frame = append(frame, 0x00, 0x00)
	frame = append(frame, frameBody...)
	header := []byte("ID3")
	header = append(header, 0x03, 0x00, 0x00)
	size := synchsafe(len(frame))
	header = append(header, size...)
	return append(header, frame...)
}

// synchsafe encodes a length using ID3's 7-bit-per-byte scheme.
func synchsafe(n int) []byte {
	return []byte{
		byte(n >> 21),
		byte(n >> 14),
		byte(n >> 7),
		byte(n),
	}
}

// SubtitleText renders deterministic cue text.
func SubtitleText(seg int) string { return fmt.Sprintf("caption-%d", seg) }

// ChapterTitle renders deterministic chapter text.
func ChapterTitle(seg int) string { return fmt.Sprintf("chapter-%d", seg) }
