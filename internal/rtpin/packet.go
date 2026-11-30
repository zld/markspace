// Package rtpin parses segmented RTP transport traces.
//
// A trace is a sequence of self-framed envelopes. Each envelope pairs a raw
// RTP packet with the byte offset its payload occupies in the reassembled
// object and a simulated arrival timestamp. The on-disk layout is:
//
//	magic   [4]byte  = "RTP1"
//	offset  uint64   // payload offset in the reassembled file
//	arrival uint64   // simulated arrival time, nanoseconds
//	length  uint32   // RTP packet byte length (<= MaxPacketBytes)
//	packet  [length]byte
package rtpin

import (
	"encoding/binary"
	"errors"
	"io"

	"github.com/pion/rtp"

	"mediakernel/internal/fault"
)

// Magic is the four-byte envelope prefix.
var Magic = [4]byte{'R', 'T', 'P', '1'}

const (
	// headerLen is magic(4) + offset(8) + arrival(8) + length(4).
	headerLen = 24
	// MaxPacketBytes bounds a single RTP packet so hostile length fields
	// cannot drive unbounded allocations.
	MaxPacketBytes = 1 << 16
)

// Segment is one parsed envelope plus its position in the trace stream.
type Segment struct {
	Offset       uint64      // payload offset in the reassembled object
	Arrival      uint64      // simulated arrival time in nanoseconds
	Packet       *rtp.Packet // parsed RTP packet
	Raw          []byte      // raw RTP bytes
	StreamOffset int64       // byte offset of this envelope in the trace
}

// Data returns the file bytes carried by this segment. In the transport
// model the reassembled object is the concatenation of RTP payloads in offset
// order; the RTP header bytes in Raw are framing, not object content.
func (s *Segment) Data() []byte {
	if s.Packet != nil {
		return s.Packet.Payload
	}
	return s.Raw
}

// TraceWriter appends envelopes to an output stream.
type TraceWriter struct {
	w io.Writer
}

// NewTraceWriter wraps w.
func NewTraceWriter(w io.Writer) *TraceWriter { return &TraceWriter{w: w} }

// Write appends one envelope. The RTP packet is marshalled by the caller's
// representation; Marshal failures are propagated unchanged.
func (tw *TraceWriter) Write(offset, arrivalNanos uint64, pkt *rtp.Packet) error {
	raw, err := pkt.Marshal()
	if err != nil {
		return fault.New(fault.CodeInvalidRTP, "marshal: %v", err)
	}
	if len(raw) > MaxPacketBytes {
		return fault.New(fault.CodeLimitExceeded, "packet %d > %d bytes", len(raw), MaxPacketBytes)
	}
	hdr := make([]byte, headerLen)
	copy(hdr[0:4], Magic[:])
	binary.BigEndian.PutUint64(hdr[4:12], offset)
	binary.BigEndian.PutUint64(hdr[12:20], arrivalNanos)
	binary.BigEndian.PutUint32(hdr[20:24], uint32(len(raw)))
	if _, err := tw.w.Write(hdr); err != nil {
		return err
	}
	_, err = tw.w.Write(raw)
	return err
}

// TraceReader is a sequential envelope reader.
type TraceReader struct {
	r   io.Reader
	pos int64 // bytes consumed from the trace stream
}

// NewTraceReader wraps r.
func NewTraceReader(r io.Reader) *TraceReader { return &TraceReader{r: r} }

// Position returns the number of trace bytes consumed so far. It is the
// stable byte offset reported with truncation faults.
func (tr *TraceReader) Position() int64 { return tr.pos }

// Next returns the next envelope. A clean end of stream returns io.EOF.
func (tr *TraceReader) Next() (*Segment, error) {
	recordStart := tr.pos
	hdr := make([]byte, headerLen)
	n, err := io.ReadFull(tr.r, hdr)
	tr.pos += int64(n)
	if errors.Is(err, io.EOF) {
		return nil, io.EOF // clean boundary: zero bytes of a new record
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, fault.New(fault.CodeTruncatedPacket,
			"envelope header truncated after %d/%d bytes", n, headerLen).AtOffset(recordStart)
	}
	if err != nil {
		return nil, err
	}
	var magic [4]byte
	copy(magic[:], hdr[0:4])
	if magic != Magic {
		return nil, fault.New(fault.CodeBadEnvelope, "bad magic %q", magic[:]).AtOffset(recordStart)
	}
	offset := binary.BigEndian.Uint64(hdr[4:12])
	arrival := binary.BigEndian.Uint64(hdr[12:20])
	length := binary.BigEndian.Uint32(hdr[20:24])
	if length == 0 {
		return nil, fault.New(fault.CodeBadEnvelope, "zero packet length").AtOffset(recordStart)
	}
	if length > MaxPacketBytes {
		return nil, fault.New(fault.CodeLimitExceeded,
			"declared packet length %d exceeds %d", length, MaxPacketBytes).AtOffset(recordStart)
	}
	raw := make([]byte, length)
	pn, perr := io.ReadFull(tr.r, raw)
	tr.pos += int64(pn)
	if perr != nil {
		return nil, fault.New(fault.CodeTruncatedPacket,
			"packet body truncated after %d/%d bytes", pn, length).AtOffset(recordStart)
	}
	pkt := &rtp.Packet{}
	if uerr := pkt.Unmarshal(raw); uerr != nil {
		return nil, fault.New(fault.CodeInvalidRTP, "rtp parse: %v", uerr).
			AtOffset(recordStart + headerLen)
	}
	return &Segment{
		Offset:       offset,
		Arrival:      arrival,
		Packet:       pkt,
		Raw:          raw,
		StreamOffset: recordStart,
	}, nil
}

// ReadAll consumes every envelope, returning them in stream order. A clean
// EOF yields the full slice with no error.
func ReadAll(r io.Reader) ([]*Segment, error) {
	tr := NewTraceReader(r)
	var out []*Segment
	for {
		seg, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, seg)
	}
}
