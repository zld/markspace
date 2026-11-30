// Package index writes a chunked, randomly accessible local index. Each chunk
// of packets is serialized with a CRC and SHA-256, flushed and fsynced before
// its checkpoint is atomically committed. On restart, committed chunks are
// verified in place; only missing or checksum-failed chunks are recomputed.
// Every entry keeps its original event-log and trace offsets for traceback.
package index

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
)

// magic markers make the on-disk format self-identifying.
var (
	fileMagic  = []byte("RTIDX1")
	chunkMagic = []byte("CHNK")
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// Entry is one indexed timeline position plus its traceback offsets.
type Entry struct {
	OrderIndex     uint32
	ExtendedSeq    uint64
	RTPTimestamp   uint32
	Source         string
	Codec          string
	ClockRate      uint32
	EventOffset    int64 // byte offset into the original event log
	EventLine      int32
	PlayStartNum   int64
	PlayStartDen   int64
	PlayDurNum     int64
	PlayDurDen     int64
	BoundaryReason string
	GapBefore      uint64
	Payload        []byte
	MP4MoofOffset  int64 // byte offset into the original media trace, -1 if none
	Keyframe       bool
}

// ChunkMeta describes one committed chunk for verification and random access.
type ChunkMeta struct {
	Index      uint32 `json:"index"`
	Offset     int64  `json:"offset"`
	Length     int64  `json:"length"`
	EntryCount uint32 `json:"entry_count"`
	CRC        uint32 `json:"crc"`
	SHA256     string `json:"sha256"`
}

// appendU32/64 and friends keep serialization explicit and deterministic.
func putU32(b *bytes.Buffer, v uint32) {
	var buf [4]byte
	binary.LittleEndian.PutUint32(buf[:], v)
	b.Write(buf[:])
}

func putU64(b *bytes.Buffer, v uint64) {
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], v)
	b.Write(buf[:])
}

func putI64(b *bytes.Buffer, v int64) { putU64(b, uint64(v)) }

func putBytes(b *bytes.Buffer, p []byte) {
	putU32(b, uint32(len(p)))
	b.Write(p)
}

func putString(b *bytes.Buffer, s string) { putBytes(b, []byte(s)) }

// MarshalEntry renders one entry in a fixed, order-determined byte sequence.
func MarshalEntry(e Entry) []byte {
	var b bytes.Buffer
	putU32(&b, e.OrderIndex)
	putU64(&b, e.ExtendedSeq)
	putU32(&b, e.RTPTimestamp)
	putString(&b, e.Source)
	putString(&b, e.Codec)
	putU32(&b, e.ClockRate)
	putI64(&b, e.EventOffset)
	putI64(&b, int64(e.EventLine))
	putI64(&b, e.PlayStartNum)
	putI64(&b, e.PlayStartDen)
	putI64(&b, e.PlayDurNum)
	putI64(&b, e.PlayDurDen)
	putString(&b, e.BoundaryReason)
	putU64(&b, e.GapBefore)
	putBytes(&b, e.Payload)
	putI64(&b, e.MP4MoofOffset)
	if e.Keyframe {
		b.WriteByte(1)
	} else {
		b.WriteByte(0)
	}
	return b.Bytes()
}

// ErrShortBuffer signals a truncated entry payload during deserialization.
var ErrShortBuffer = errors.New("index: truncated entry buffer")

func getU32(p []byte, at int) (uint32, int, error) {
	if at+4 > len(p) {
		return 0, 0, ErrShortBuffer
	}
	return binary.LittleEndian.Uint32(p[at:]), at + 4, nil
}

func getU64(p []byte, at int) (uint64, int, error) {
	if at+8 > len(p) {
		return 0, 0, ErrShortBuffer
	}
	return binary.LittleEndian.Uint64(p[at:]), at + 8, nil
}

func getI64(p []byte, at int) (int64, int, error) {
	v, n, err := getU64(p, at)
	return int64(v), n, err
}

func getBytes(p []byte, at int) ([]byte, int, error) {
	n, at2, err := getU32(p, at)
	if err != nil || at2+int(n) > len(p) {
		return nil, 0, ErrShortBuffer
	}
	return p[at2 : at2+int(n)], at2 + int(n), nil
}

func getString(p []byte, at int) (string, int, error) {
	v, n, err := getBytes(p, at)
	return string(v), n, err
}

// UnmarshalEntry parses one entry previously produced by MarshalEntry.
func UnmarshalEntry(p []byte) (Entry, error) {
	var e Entry
	var err error
	at := 0
	if e.OrderIndex, at, err = getU32(p, at); err != nil {
		return e, err
	}
	if e.ExtendedSeq, at, err = getU64(p, at); err != nil {
		return e, err
	}
	if e.RTPTimestamp, at, err = getU32(p, at); err != nil {
		return e, err
	}
	if v, n, e2 := getString(p, at); e2 != nil {
		return e, e2
	} else {
		e.Source, at = v, n
	}
	if v, n, e2 := getString(p, at); e2 != nil {
		return e, e2
	} else {
		e.Codec, at = v, n
	}
	if e.ClockRate, at, err = getU32(p, at); err != nil {
		return e, err
	}
	if e.EventOffset, at, err = getI64(p, at); err != nil {
		return e, err
	}
	if v, at2, e2 := getI64(p, at); e2 != nil {
		return e, e2
	} else {
		e.EventLine, at = int32(v), at2
	}
	if e.PlayStartNum, at, err = getI64(p, at); err != nil {
		return e, err
	}
	if e.PlayStartDen, at, err = getI64(p, at); err != nil {
		return e, err
	}
	if e.PlayDurNum, at, err = getI64(p, at); err != nil {
		return e, err
	}
	if e.PlayDurDen, at, err = getI64(p, at); err != nil {
		return e, err
	}
	if v, n, e2 := getString(p, at); e2 != nil {
		return e, e2
	} else {
		e.BoundaryReason, at = v, n
	}
	if e.GapBefore, at, err = getU64(p, at); err != nil {
		return e, err
	}
	if v, n, e2 := getBytes(p, at); e2 != nil {
		return e, e2
	} else {
		e.Payload, at = v, n
	}
	if e.MP4MoofOffset, _, err = getI64(p, at); err != nil {
		return e, err
	}
	at += 8
	if at >= len(p) {
		return e, ErrShortBuffer
	}
	e.Keyframe = p[at] != 0
	return e, nil
}

// hashPayload returns the CRC32 and hex SHA-256 of an entries payload.
func hashPayload(payload []byte) (uint32, string) {
	sum := sha256.Sum256(payload)
	return crc32.Checksum(payload, crcTable), hex.EncodeToString(sum[:])
}
