// Package ing is the RTP/RTCP packet-ingest module. Records are read from a
// local file in input order; each record is a one-byte type, a four-byte
// big-endian payload length, and the raw RTP or RTCP bytes. The reader never
// reorders records: ordering is the reorder module's job.
package ing

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"regress/internal"
)

// RecordType identifies the payload of one record.
type RecordType uint8

const (
	// RecordRTP carries one raw RTP packet.
	RecordRTP RecordType = 0x01
	// RecordRTCP carries one raw RTCP compound or single packet.
	RecordRTCP RecordType = 0x02
)

func (t RecordType) String() string {
	switch t {
	case RecordRTP:
		return "rtp"
	case RecordRTCP:
		return "rtcp"
	default:
		return fmt.Sprintf("unknown(0x%02x)", uint8(t))
	}
}

// HeaderSize and LengthSize are the fixed record framing sizes.
const (
	HeaderSize = 5
	LengthSize = 4
	// MaxPayload bounds a single record so one corrupt length cannot force
	// an unbounded buffering of a malformed file.
	MaxPayload = 1 << 20
)

// Record is one framed input record. Offset is the byte offset of the type
// byte in the input file; Index is the zero-based record ordinal.
type Record struct {
	Index   int
	Offset  int64
	Type    RecordType
	Payload []byte
}

// Reader streams records from a local file. Payload slices returned by Next
// are valid until the following call; callers that retain payloads must copy
// them. This bounds memory use independent of file size.
type Reader struct {
	path   string
	f      *os.File
	br     *bufio.Reader
	offset int64
	index  int
	buf    []byte
	err    error
}

// Open opens the named local file for record reading.
func Open(path string) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, core.Wrap(core.CodeIO, core.PhaseRecord, err, "open input %q", path)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, core.Wrap(core.CodeIO, core.PhaseRecord, err, "stat input %q", path)
	}
	if info.IsDir() {
		f.Close()
		return nil, core.NewError(core.CodeParamInvalid, core.PhaseRecord, "input %q is a directory", path)
	}
	return &Reader{
		path: path,
		f:    f,
		br:   bufio.NewReaderSize(f, 64<<10),
	}, nil
}

// Close releases the underlying file.
func (r *Reader) Close() error {
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// Err returns the sticky read error, if any. Once set, every later Next call
// returns it without reading further, so a malformed stream stops cleanly.
func (r *Reader) Err() error { return r.err }

// Next returns the next record in input order. It returns io.EOF at a clean
// end of file and a *core.Error for malformed framing. After any error the
// reader is exhausted: no later record is returned.
func (r *Reader) Next() (*Record, error) {
	if r.err != nil {
		return nil, r.err
	}
	start := r.offset
	header := make([]byte, HeaderSize)
	if err := r.readFull(header); err != nil {
		if err == io.EOF {
			return nil, io.EOF
		}
		return nil, r.fail(core.Wrap(core.CodeRecordTruncatedHeader, core.PhaseRecord, err,
			"record %d header at offset %d is truncated", r.index, start).WithOffset(start))
	}
	typ := RecordType(header[0])
	if typ != RecordRTP && typ != RecordRTCP {
		return nil, r.fail(core.NewError(core.CodeRecordTypeInvalid, core.PhaseRecord,
			"record %d has unknown type 0x%02x", r.index, header[0]).WithOffset(start))
	}
	length := binary.BigEndian.Uint32(header[1:])
	if length > MaxPayload {
		return nil, r.fail(core.NewError(core.CodeRecordLengthInvalid, core.PhaseRecord,
			"record %d declares %d payload bytes, limit is %d", r.index, length, MaxPayload).WithOffset(start))
	}
	if cap(r.buf) < int(length) {
		r.buf = make([]byte, length)
	}
	payload := r.buf[:length]
	if err := r.readFull(payload); err != nil {
		return nil, r.fail(core.Wrap(core.CodeRecordTruncatedBody, core.PhaseRecord, err,
			"record %d declares %d payload bytes", r.index, length).WithOffset(start))
	}
	rec := &Record{
		Index:   r.index,
		Offset:  start,
		Type:    typ,
		Payload: payload,
	}
	r.index++
	return rec, nil
}

// readFull fills p, translating a clean EOF at a record boundary into io.EOF
// and any other short read into io.ErrUnexpectedEOF.
func (r *Reader) readFull(p []byte) error {
	n, err := io.ReadFull(r.br, p)
	r.offset += int64(n)
	if err == io.EOF && n == 0 {
		return io.EOF
	}
	if err == io.ErrUnexpectedEOF || (err == io.EOF && n > 0) {
		return io.ErrUnexpectedEOF
	}
	if err != nil {
		return err
	}
	return nil
}

func (r *Reader) fail(err error) error {
	r.err = err
	return err
}

// ReadAll reads every record from path. It is a convenience for small,
// trusted fixtures; the streaming Reader is preferred for large inputs.
func ReadAll(path string) ([]Record, error) {
	r, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []Record
	for {
		rec, err := r.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		cp := make([]byte, len(rec.Payload))
		copy(cp, rec.Payload)
		rec.Payload = cp
		out = append(out, *rec)
	}
}
