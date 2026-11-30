package ingest

import (
	"encoding/binary"
	"hash/crc32"
	"io"

	"mediad/internal/model"
)

// Writer emits the framed record stream consumed by Reader. The two share
// one wire format, so a round trip preserves offsets, flags and CRCs.
type Writer struct {
	w      io.Writer
	offset int64
}

// NewWriter wraps an output stream.
func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

// WriteFrame emits one record and returns its starting byte offset in the
// stream. When declaredLen exceeds len(payload) the frame is marked
// truncated. When crc is nil the IEEE CRC-32 of payload is used; pass an
// explicit value to simulate on-wire corruption.
func (wr *Writer) WriteFrame(rtcp bool, payload []byte, declaredLen uint32, crc *uint32) (int64, error) {
	if len(payload) > model.MaxRecordBytes {
		return 0, model.NewError(model.StageIngest, "frame exceeds maximum record length", ErrFrameTooBig)
	}
	start := wr.offset
	var flags uint32
	if rtcp {
		flags |= FlagRTCP
	}
	truncated := declaredLen > uint32(len(payload))
	if truncated {
		flags |= FlagTruncated
	}
	if declaredLen == 0 && !truncated {
		declaredLen = uint32(len(payload))
	}

	header := make([]byte, 0, 16)
	header = append(header, frameMagic[:]...)
	header = binary.BigEndian.AppendUint32(header, flags)
	header = binary.BigEndian.AppendUint32(header, uint32(len(payload)))
	if truncated {
		header = binary.BigEndian.AppendUint32(header, declaredLen)
	}

	sum := crc32.ChecksumIEEE(payload)
	if crc != nil {
		sum = *crc
	}
	trailer := binary.BigEndian.AppendUint32(nil, sum)

	if _, err := wr.w.Write(header); err != nil {
		return 0, model.NewError(model.StageIngest, "header write failed: "+err.Error(), err)
	}
	if _, err := wr.w.Write(payload); err != nil {
		return 0, model.NewError(model.StageIngest, "payload write failed: "+err.Error(), err)
	}
	if _, err := wr.w.Write(trailer); err != nil {
		return 0, model.NewError(model.StageIngest, "crc write failed: "+err.Error(), err)
	}
	wr.offset = start + int64(len(header)+len(payload)+len(trailer))
	return start, nil
}
