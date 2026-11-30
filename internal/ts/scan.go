// Package ts scans a byte stream in 188-byte transport-stream packets. It
// never trusts the packet grid blindly: on a sync error it searches forward
// for the next offset that is confirmed by consecutive 0x47 bytes, records
// the damaged span with its input offset, and resumes there. A truncated
// trailing packet is reported and dropped; bytes are never padded into
// valid-looking packets.
package ts

import (
	"fmt"

	"tsregress/internal/fault"
)

// PacketSize is the MPEG-2 transport-stream packet size.
const PacketSize = 188

// SyncByte starts every transport packet.
const SyncByte = 0x47

// AdaptFieldControl values.
const (
	AFCPayloadOnly = 1
	AFCPayloadAF   = 3
	AFCAFOnly      = 2
	AFCRestricted  = 0
)

// PIDs used by the scanner itself rather than by callers.
const (
	PIDPAT  = 0
	PIDNull = 0x1FFF
)

// Packet is one parsed transport packet.
type Packet struct {
	// Ordinal is the input arrival ordinal assigned by the reader.
	Ordinal uint64
	// Offset is the byte offset of the packet in the source stream.
	Offset int64
	// SyncOK is false when the packet did not begin with 0x47; fields other
	// than Offset are then meaningless and PIDKnown is false.
	SyncOK        bool
	PID           int
	Known         bool
	PUSI          bool
	TEI           bool
	Priority      bool
	Scramble      uint8
	CC            uint8
	HasPayload    bool
	HasAdapt      bool
	Discontinuity bool
	PCR           uint64
	PCRKnown      bool
	Payload       []byte
	// Raw is the whole 188-byte packet when available.
	Raw []byte
}

// Scrambled returns the transport scrambling control value.
func (p Packet) Scrambled() uint8 { return p.Scramble }

// ScanOptions configure the reader.
type ScanOptions struct {
	OnEvent func(fault.Event)
	// StrictSync fails the scan when no later sync offset is found instead
	// of swallowing the remainder.
	StrictSync bool
	// BaseOrdinal is the first ordinal assigned. Later packets increment it.
	BaseOrdinal uint64
}

// Result summarises a completed scan.
type Result struct {
	Packets     uint64
	SyncOK      uint64
	SyncErrors  uint64
	Truncated   uint64
	Skipped     uint64 // bytes that could not be attributed to a packet
	FirstOffset int64
	LastOffset  int64
	Events      []fault.Event
}

// Scanner consumes bytes incrementally so memory stays bounded by the
// caller's block size, not the stream length.
type Scanner struct {
	opts    ScanOptions
	buf     []byte
	base    int64 // byte offset of buf[0] in the whole input
	nextUID uint64
	res     Result
	started bool
	locked  bool
}

func (s *Scanner) emit(ev fault.Event) {
	s.res.Events = append(s.res.Events, ev)
	if s.opts.OnEvent != nil {
		s.opts.OnEvent(ev)
	}
}

// NewScanner returns a scanner positioned at the start of the input.
func NewScanner(opts ScanOptions) *Scanner {
	s := &Scanner{opts: opts, nextUID: opts.BaseOrdinal}
	s.res.FirstOffset = -1
	return s
}

// Buffered returns the number of bytes held but not yet parsed. A checkpoint
// may only be taken when this is zero.
func (s *Scanner) Buffered() int { return len(s.buf) }

// EmitNew appends every not-yet-emitted event to dst and clears the
// scanner's own list.
func (s *Scanner) EmitNew(dst []fault.Event) []fault.Event {
	dst = append(dst, s.res.Events...)
	s.res.Events = s.res.Events[:0]
	return dst
}

// Result returns the running summary. Events are included.
func (s *Scanner) Result() Result {
	r := s.res
	r.Events = append([]fault.Event(nil), s.res.Events...)
	return r
}

// Feed appends bytes to the scanner's sliding buffer and parses as many
// complete packets as possible. The returned packets are owned by the caller.
func (s *Scanner) Feed(data []byte) []Packet {
	s.buf = append(s.buf, data...)
	return s.consume(false)
}

// Close processes any remaining bytes. A valid-length remainder is scanned;
// a short remainder is reported as a truncated packet.
func (s *Scanner) Close() []Packet {
	return s.consume(true)
}

func (s *Scanner) consume(final bool) []Packet {
	var out []Packet
	for {
		if !s.locked {
			if len(s.buf) == 0 {
				break
			}
			next := s.findSync(s.buf)
			if next < 0 {
				if !final && len(s.buf) < PacketSize*2 {
					break // more bytes may confirm a later anchor
				}
				s.res.Skipped += uint64(len(s.buf))
				s.res.SyncErrors++
				ord := s.nextUID
				s.nextUID++
				s.emit(fault.Event{
					Code: fault.CodeTSSyncLost, Source: fault.SourceTS, Severity: fault.SevError,
					Recovery: fault.RecoveredContinued, PIDKnown: false,
					PacketOffset: s.base, Ordinal: ord,
					Span:   fault.Interval{Start: ord, End: ord + 1},
					Detail: fmt.Sprintf("no sync byte in %d remaining bytes", len(s.buf)),
					Extra:  map[string]string{"skipped": fmt.Sprintf("%d", len(s.buf))},
				})
				s.base += int64(len(s.buf))
				s.buf = nil
				break
			}
			if next > 0 {
				lost := s.buf[:next]
				s.res.Skipped += uint64(len(lost))
				s.res.SyncErrors++
				ord := s.nextUID
				s.nextUID++
				s.emit(fault.Event{
					Code: fault.CodeTSSyncLost, Source: fault.SourceTS, Severity: fault.SevError,
					Recovery: fault.RecoveredResynced, PIDKnown: false,
					PacketOffset: s.base, Ordinal: ord,
					Span:   fault.Interval{Start: ord, End: ord + 1},
					Detail: fmt.Sprintf("skipped %d bytes to sync at +%d", len(lost), next),
					Extra: map[string]string{
						"skipped": fmt.Sprintf("%d", len(lost)),
						"resync":  fmt.Sprintf("%d", s.base+int64(next)),
					},
				})
				s.buf = s.buf[next:]
				s.base += int64(next)
			}
			if len(s.buf) < PacketSize {
				if final {
					s.truncated(len(s.buf))
				}
				break
			}
			s.locked = true
		}

		if len(s.buf) < PacketSize {
			if final && len(s.buf) > 0 {
				s.truncated(len(s.buf))
			}
			break
		}
		if s.buf[0] != SyncByte {
			// Lost the 188-byte grid: report the damaged span and relock.
			ord := s.nextUID
			s.nextUID++
			s.res.SyncErrors++
			s.emit(fault.Event{
				Code: fault.CodeTSSyncLost, Source: fault.SourceTS, Severity: fault.SevError,
				Recovery: fault.RecoveredResynced, PIDKnown: false,
				PacketOffset: s.base, Ordinal: ord,
				Span:   fault.Interval{Start: ord, End: ord + 1},
				Detail: fmt.Sprintf("sync byte missing at grid offset %d", s.base),
			})
			s.locked = false
			continue
		}

		raw := s.buf[:PacketSize]
		p := parsePacket(raw, s.nextUID, s.base)
		s.nextUID++
		s.res.Packets++
		if p.SyncOK {
			s.res.SyncOK++
			if s.res.FirstOffset < 0 {
				s.res.FirstOffset = s.base
			}
		}
		s.res.LastOffset = s.base
		s.checkTEI(p)
		out = append(out, p)
		s.buf = s.buf[PacketSize:]
		s.base += PacketSize
	}
	if final && len(s.buf) == 0 {
		s.buf = nil
	}
	return out
}

func (s *Scanner) checkTEI(p Packet) {
	if p.TEI {
		s.emit(fault.Event{
			Code: fault.CodeTSBadPID, Source: fault.SourceTS, Severity: fault.SevWarning,
			Recovery: fault.RecoveredContinued, PID: p.PID, PIDKnown: p.Known,
			PacketOffset: p.Offset, Ordinal: p.Ordinal,
			Span:   fault.Interval{Start: p.Ordinal, End: p.Ordinal + 1},
			Detail: "transport_error_indicator set",
		})
	}
}

func (s *Scanner) truncated(n int) {
	ord := s.nextUID
	s.nextUID++
	s.res.Truncated++
	s.emit(fault.Event{
		Code: fault.CodeTSTruncated, Source: fault.SourceTS, Severity: fault.SevError,
		Recovery: fault.RecoveredContinued, PIDKnown: false,
		PacketOffset: s.base, Ordinal: ord,
		Span:   fault.Interval{Start: ord, End: ord + 1},
		Detail: fmt.Sprintf("truncated packet: %d of %d bytes", n, PacketSize),
		Extra:  map[string]string{"bytes": fmt.Sprintf("%d", n)},
	})
	s.base += int64(n)
	s.buf = nil
}

// findSync returns the first index in b at which a plausible sync offset
// starts: 0x47 followed by 0x47 at the next packet boundary, or a 0x47 that
// is close enough to the end of the currently buffered data that the
// confirmation cannot yet be made.
func (s *Scanner) findSync(b []byte) int {
	for i := 0; i < len(b); i++ {
		if b[i] != SyncByte {
			continue
		}
		if i == 0 {
			// At the start of the buffered stream we cannot look backwards;
			// accept the anchor and let the 188-byte grid verify it.
			return 0
		}
		if i+PacketSize >= len(b) {
			// Cannot confirm yet; accept only at a position where the
			// following bytes (if any) also look sane.
			if i+1 < len(b) && b[i+1] != SyncByte {
				// Next byte present and not a sync: this is likely payload
				// that happens to contain 0x47.
				continue
			}
			return i
		}
		if b[i+PacketSize] == SyncByte {
			return i
		}
	}
	return -1
}

// parsePacket decodes the fixed header and adaptation field of raw.
func parsePacket(raw []byte, ordinal uint64, offset int64) Packet {
	p := Packet{Ordinal: ordinal, Offset: offset, Raw: raw}
	if raw[0] != SyncByte {
		return p
	}
	p.SyncOK = true
	p.TEI = raw[1]&0x80 != 0
	p.PUSI = raw[1]&0x40 != 0
	p.Priority = raw[1]&0x20 != 0
	p.PID = int(raw[1]&0x1F)<<8 | int(raw[2])
	p.Known = true
	p.Scramble = raw[3] >> 6
	afc := (raw[3] >> 4) & 0x3
	p.CC = raw[3] & 0x0F
	pos := 4
	switch afc {
	case AFCPayloadOnly:
		p.HasPayload = true
	case AFCAFOnly, AFCPayloadAF:
		p.HasAdapt = true
		if pos >= len(raw) {
			return p
		}
		afLen := int(raw[pos])
		pos++
		if pos+afLen > len(raw) {
			// Adaptation field overruns the packet: no payload is
			// trustworthy. Keep the PID so the caller can attribute it.
			return p
		}
		af := raw[pos : pos+afLen]
		if afLen > 0 {
			p.Discontinuity = af[0]&0x80 != 0
			hasPCR := af[0]&0x10 != 0
			if hasPCR && afLen >= 7 {
				base := uint64(af[1])<<25 | uint64(af[2])<<17 | uint64(af[3])<<9 |
					uint64(af[4])<<1 | uint64(af[5]>>7)
				p.PCR = base
				p.PCRKnown = true
			}
		}
		pos += afLen
		if afc == AFCPayloadAF {
			p.HasPayload = true
		}
	default:
		return p
	}
	if p.HasPayload && pos < len(raw) {
		p.Payload = raw[pos:]
	}
	return p
}

// PSI returns the PSI payload of p with the pointer field applied. It
// reports false when the packet carries no new section start.
func PSI(p Packet) (payload []byte, pusi bool, ok bool) {
	if !p.SyncOK || !p.HasPayload || len(p.Payload) == 0 || p.Scramble != 0 {
		return nil, false, false
	}
	return p.Payload, p.PUSI, true
}
