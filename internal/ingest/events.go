// Package ingest reads the text event log. Each decoded record carries its
// byte offset into the original file so every downstream structure can trace
// back to it. Malformed lines are returned as structured errors while reading
// continues: a corrupt record never silently disappears.
package ingest

import (
	"bufio"
	"encoding/base64"
	"io"
	"strconv"
	"strings"

	"github.com/pion/rtp"

	merrors "rtrepair/internal/errors"
	"rtrepair/internal/model"
)

// formatVersion is the event-log wire version produced and consumed here.
const formatVersion = 1

// maxLineSize bounds a single record; lines larger are malformed input.
const maxLineSize = 4 * 1024 * 1024

// Reader streams decoded events from an event log.
type Reader struct {
	src    string
	sc     *bufio.Scanner
	offset int64 // byte offset of the current line in the source
	line   int
}

// NewReader wraps an event log. src is the logical source name used on
// structured errors and packet records.
func NewReader(r io.Reader, src string) *Reader {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	return &Reader{src: src, sc: sc}
}

// Next returns the next event, or io.EOF at a clean end. A non-nil error is a
// malformed/corrupt record; the reader is still positioned on the following
// line, so callers collect the error and call Next again.
func (r *Reader) Next() (*model.Event, error) {
	for r.sc.Scan() {
		raw := r.sc.Bytes()
		lineStart := r.offset
		lineNo := r.line + 1
		// Count this line plus its newline; the final line may lack one.
		r.offset += int64(len(raw)) + 1
		r.line = lineNo

		line := strings.TrimSpace(string(raw))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) < 2 {
			return nil, merrors.New(merrors.StageIngest, merrors.ReasonMalformedLine, r.src, lineStart, "missing fields")
		}
		switch model.EventKind(fields[0]) {
		case model.KindRTP:
			ev, err := r.parsePacket(fields, lineStart, lineNo)
			if err != nil {
				return nil, err
			}
			return ev, nil
		case model.KindSourceSwitch, model.KindClockRewind:
			if len(fields) != 3 {
				return nil, merrors.New(merrors.StageIngest, merrors.ReasonMalformedLine, r.src, lineStart, "boundary record fields")
			}
			if err := verifyChecksum(line); err != nil {
				return nil, merrors.Wrap(merrors.StageIngest, merrors.ReasonBadChecksum, r.src, lineStart, "boundary checksum", err)
			}
			return &model.Event{Kind: model.EventKind(fields[0]), Line: lineNo, Offset: lineStart, Source: fields[1]}, nil
		default:
			return nil, merrors.New(merrors.StageIngest, merrors.ReasonMalformedLine, r.src, lineStart, "unknown record kind")
		}
	}
	if err := r.sc.Err(); err != nil {
		return nil, merrors.Wrap(merrors.StageIngest, merrors.ReasonIO, r.src, r.offset, "scan failed", err)
	}
	return nil, io.EOF
}

// parsePacket decodes: rtp|source|clockrate|codec|base64(rtp packet)|crc
func (r *Reader) parsePacket(fields []string, start int64, lineNo int) (*model.Event, error) {
	if len(fields) != 6 {
		return nil, merrors.New(merrors.StageIngest, merrors.ReasonMalformedLine, r.src, start, "rtp record wants 6 fields")
	}
	if err := verifyChecksum(strings.Join(fields[:5], "|") + "|" + fields[5]); err != nil {
		return nil, merrors.Wrap(merrors.StageIngest, merrors.ReasonBadChecksum, r.src, start, "packet checksum", err)
	}
	rate, err := strconv.ParseUint(fields[2], 10, 32)
	if err != nil || rate == 0 {
		return nil, merrors.New(merrors.StageIngest, merrors.ReasonMalformedLine, r.src, start, "invalid clock rate")
	}
	codec := model.Codec(fields[3])
	if codec != model.CodecOpus && codec != model.CodecAAC {
		return nil, merrors.New(merrors.StageIngest, merrors.ReasonUnsupported, r.src, start, "unsupported codec")
	}
	raw, err := base64.StdEncoding.DecodeString(fields[4])
	if err != nil {
		return nil, merrors.Wrap(merrors.StageIngest, merrors.ReasonMalformedLine, r.src, start, "base64 payload", err)
	}
	var pkt rtp.Packet
	if err := pkt.Unmarshal(raw); err != nil {
		return nil, merrors.Wrap(merrors.StageIngest, merrors.ReasonMalformedLine, r.src, start, "rtp header", err)
	}
	rec := &model.PacketRecord{
		Line:      lineNo,
		Offset:    start,
		Source:    fields[1],
		ClockRate: uint32(rate),
		Codec:     codec,
		Header:    pkt.Header,
		Payload:   append([]byte(nil), pkt.Payload...),
		Raw:       append([]byte(nil), raw...),
	}
	return &model.Event{Kind: model.KindRTP, Line: lineNo, Offset: start, Source: rec.Source, Packet: rec}, nil
}
