// Package ingest reads the local framed RTP/RTCP record stream. Every
// record is delivered with its raw byte offset in the input so anomalies can
// be traced back to an exact input position.
//
// Wire frame (all integers big-endian):
//
//	"MDR1" | flags u32 | actualLen u32 | [declaredLen u32] | payload | crc32 u32
//
// flags bit 0 marks an RTCP (otherwise RTP) record; bit 1 means the record
// was truncated on the wire (declaredLen > actualLen) and declaredLen follows.
// The CRC is IEEE CRC-32 over the payload only. No data is fabricated to fill
// a truncated record.
package ingest

import (
	"bufio"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"

	"mediad/internal/model"
)

// Frame flags.
const (
	FlagRTCP      uint32 = 1 << 0
	FlagTruncated uint32 = 1 << 1
)

var frameMagic = [4]byte{'M', 'D', 'R', '1'}

// Sentinel failures for malformed framing. These are fatal input errors and
// produce a non-zero process exit, unlike per-record anomalies.
var (
	ErrBadMagic      = errors.New("ingest: bad frame magic")
	ErrFrameTooBig   = errors.New("ingest: frame exceeds maximum record length")
	ErrBadLength     = errors.New("ingest: invalid frame length fields")
	ErrUnexpectedEOF = errors.New("ingest: truncated frame header")
)

// Record is one framed packet with its exact raw input position.
type Record struct {
	Offset    int64 // offset of the frame magic in the input stream
	FrameLen  int64 // total bytes the frame occupies on the wire
	IsRTCP    bool
	Truncated bool
	Declared  uint32 // length the sender intended; equals len(Payload) when not truncated
	Payload   []byte
	CRC       uint32 // CRC carried by the frame
	CRCValid  bool   // recomputed CRC matches the carried one
}

// Reader consumes frames from an input stream.
type Reader struct {
	r      *bufio.Reader
	offset int64
}

// NewReader wraps an input stream.
func NewReader(r io.Reader) *Reader {
	return &Reader{r: bufio.NewReader(r)}
}

func (rd *Reader) readFull(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := io.ReadFull(rd.r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// truncated wraps any read failure after a frame started as a structured
// truncated-frame error, including a plain EOF (the magic already committed
// us to another frame, so a clean end of stream is impossible here). The
// cause is intentionally the ErrUnexpectedEOF sentinel rather than the raw
// read error, so the result never satisfies errors.Is(io.EOF) and cannot be
// mistaken for a clean end of stream.
func (rd *Reader) truncated(start int64, err error) error {
	return model.NewOffsetError(model.StageIngest, start,
		ErrUnexpectedEOF.Error()+": "+err.Error(), ErrUnexpectedEOF)
}

// Next returns the next record or io.EOF at a clean end of stream.
func (rd *Reader) Next() (*Record, error) {
	start := rd.offset
	magic, err := rd.readFull(4)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, model.NewOffsetError(model.StageIngest, start, ErrUnexpectedEOF.Error(), err)
		}
		return nil, model.NewOffsetError(model.StageIngest, start, "read magic failed", err)
	}
	if magic[0] != frameMagic[0] || magic[1] != frameMagic[1] ||
		magic[2] != frameMagic[2] || magic[3] != frameMagic[3] {
		return nil, model.NewOffsetError(model.StageIngest, start, ErrBadMagic.Error(), ErrBadMagic)
	}
	rd.offset += 4

	head, err := rd.readFull(8)
	if err != nil {
		return nil, rd.truncated(start, err)
	}
	rd.offset += 8
	flags := binary.BigEndian.Uint32(head[0:4])
	actual := binary.BigEndian.Uint32(head[4:8])
	if actual > model.MaxRecordBytes {
		return nil, model.NewOffsetError(model.StageIngest, start, ErrFrameTooBig.Error(), ErrFrameTooBig)
	}

	declared := actual
	if flags&FlagTruncated != 0 {
		db, err := rd.readFull(4)
		if err != nil {
			return nil, rd.truncated(start, err)
		}
		rd.offset += 4
		declared = binary.BigEndian.Uint32(db)
		if declared > model.MaxRecordBytes || declared < actual {
			return nil, model.NewOffsetError(model.StageIngest, start, ErrBadLength.Error(), ErrBadLength)
		}
	}

	payload, err := rd.readFull(int(actual))
	if err != nil {
		return nil, rd.truncated(start, err)
	}
	rd.offset += int64(actual)
	crcBuf, err := rd.readFull(4)
	if err != nil {
		return nil, rd.truncated(start, err)
	}
	rd.offset += 4
	carried := binary.BigEndian.Uint32(crcBuf)
	got := crc32.ChecksumIEEE(payload)

	return &Record{
		Offset:    start,
		FrameLen:  rd.offset - start,
		IsRTCP:    flags&FlagRTCP != 0,
		Truncated: flags&FlagTruncated != 0,
		Declared:  declared,
		Payload:   payload,
		CRC:       carried,
		CRCValid:  got == carried,
	}, nil
}

// ReadAll drains the reader. It returns all records in input order.
func ReadAll(r io.Reader) ([]*Record, error) {
	rd := NewReader(r)
	var out []*Record
	for {
		rec, err := rd.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
}
