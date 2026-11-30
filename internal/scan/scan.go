// Package scan recognises complete elementary-stream units in raw bitstreams
// and records their byte offsets. It never indexes a unit whose end boundary
// cannot be confirmed, and it keeps scanning past corrupt units when the next
// boundary is still discoverable.
package scan

import (
	"errors"
	"fmt"
	"io"

	"medialint/internal/model"
)

// Codec identifies a raw elementary-stream format.
type Codec string

const (
	CodecH264 Codec = "h264"
	CodecH265 Codec = "h265"
	CodecAV1  Codec = "av1"
)

// Valid reports whether the codec is supported by the scanner.
func (c Codec) Valid() bool {
	switch c {
	case CodecH264, CodecH265, CodecAV1:
		return true
	}
	return false
}

// String returns the wire name of the codec.
func (c Codec) String() string { return string(c) }

// DefaultMaxBytes is the default single-buffer ceiling for one input.
const DefaultMaxBytes = 32 << 20

// Config controls a scan.
type Config struct {
	Codec    Codec
	MaxBytes int64
}

func (c Config) limit() int64 {
	if c.MaxBytes <= 0 {
		return DefaultMaxBytes
	}
	return c.MaxBytes
}

// UnitKind classifies a scanned unit.
type UnitKind string

const (
	KindParameterSet UnitKind = "parameter-set"
	KindSEI          UnitKind = "sei"
	KindFrame        UnitKind = "frame"
	KindEndOfStream  UnitKind = "end-of-stream"
	KindMetadata     UnitKind = "metadata"
	KindTileGroup    UnitKind = "tile-group"
)

// Unit is one scan result with offsets preserved.
type Unit struct {
	Ordinal      int
	FrameOrdinal int // -1 for units that are not complete frames
	Codec        Codec
	Kind         UnitKind
	Name         string // e.g. "idr", "sps", "obu-frame"
	Start        int64  // first byte of the start code / OBU header
	HeaderLen    int    // start-code length or OBU header length including size
	PayloadStart int64
	End          int64 // exclusive
	Keyframe     bool
	Complete     bool
	Truncated    bool
	Corrupt      bool
	Detail       string
}

// Bytes returns the full on-disk range of the unit.
func (u Unit) Bytes() model.ByteRange { return model.ByteRange{Start: u.Start, End: u.End} }

// Payload returns the range excluding the start code / OBU header.
func (u Unit) Payload() model.ByteRange {
	return model.ByteRange{Start: u.PayloadStart, End: u.End}
}

func (u Unit) size() int64 { return u.End - u.Start }

// Result is the outcome of scanning one input buffer.
type Result struct {
	Codec       Codec
	Size        int64
	Units       []Unit
	Findings    []*model.Error
	Frames      int
	Keyframes   int
	VideoBytes  int64
	FirstOffset int64 // first confirmed unit start, -1 when none
}

// ErrLimitExceeded is returned when an input exceeds Config.MaxBytes.
var ErrLimitExceeded = errors.New("scan: input exceeds configured buffer limit")

// ScanReader reads at most Config.MaxBytes+1 bytes into one buffer and scans
// it. Exceeding the limit is an explicit failure, never a silent truncation.
func ScanReader(r io.Reader, cfg Config) (Result, error) {
	if !cfg.Codec.Valid() {
		return Result{}, fmt.Errorf("scan: unsupported codec %q", cfg.Codec)
	}
	limit := cfg.limit()
	buf, err := readBounded(r, limit)
	if err != nil {
		var le *limitError
		if errors.As(err, &le) {
			res := Result{Codec: cfg.Codec, Size: le.size}
			res.Findings = append(res.Findings, model.NewError(model.CodeScanLimitExceeded, "scan", "input").
				WithBytes(model.ByteRange{Start: 0, End: le.size}).
				WithFailByte(le.size).
				WithDeviations(0, le.size-limit).
				WithDetail("input is %d bytes, configured limit is %d", le.size, limit))
			return res, fmt.Errorf("%w: %d > %d", ErrLimitExceeded, le.size, limit)
		}
		return Result{}, fmt.Errorf("scan: read input: %w", err)
	}
	return Scan(buf, cfg), nil
}

type limitError struct{ size int64 }

func (e *limitError) Error() string { return fmt.Sprintf("limit exceeded at %d bytes", e.size) }

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	buf, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(buf)) > limit {
		return nil, &limitError{size: int64(len(buf))}
	}
	return buf, nil
}

// Scan scans one already-bounded buffer. The caller owns the buffer.
func Scan(data []byte, cfg Config) Result {
	switch cfg.Codec {
	case CodecH264, CodecH265:
		return scanNAL(data, cfg.Codec)
	case CodecAV1:
		return scanOBU(data)
	default:
		res := Result{Codec: cfg.Codec, Size: int64(len(data)), FirstOffset: -1}
		res.Findings = append(res.Findings, model.NewError(model.CodeScanUnsupported, "scan", "input").
			WithDetail("unsupported codec %q", cfg.Codec))
		return res
	}
}

// Frames returns complete frame units in stream order.
func (r Result) FramesList() []Unit {
	out := make([]Unit, 0, r.Frames)
	for _, u := range r.Units {
		if u.Complete && !u.Corrupt && u.Kind == KindFrame {
			out = append(out, u)
		}
	}
	return out
}

// KeyframeList returns complete keyframe units in stream order.
func (r Result) KeyframeList() []Unit {
	out := make([]Unit, 0, r.Keyframes)
	for _, u := range r.Units {
		if u.Complete && !u.Corrupt && u.Kind == KindFrame && u.Keyframe {
			out = append(out, u)
		}
	}
	return out
}

// FindByBytes locates the unit whose full range equals br.
func (r Result) FindByBytes(br model.ByteRange) (Unit, bool) {
	for _, u := range r.Units {
		if u.Bytes() == br {
			return u, true
		}
	}
	return Unit{}, false
}

// Incomplete returns units whose boundaries could not be confirmed.
func (r Result) Incomplete() []Unit {
	var out []Unit
	for _, u := range r.Units {
		if u.Truncated {
			out = append(out, u)
		}
	}
	return out
}

// sizing helpers keep counters consistent across both scanners.

func (r *Result) addUnit(u Unit) {
	u.Ordinal = len(r.Units)
	if u.Kind == KindFrame && u.Complete && !u.Corrupt {
		u.FrameOrdinal = r.Frames
		r.Frames++
		if u.Keyframe {
			r.Keyframes++
		}
	} else {
		u.FrameOrdinal = -1
	}
	if u.Complete && !u.Truncated && u.Kind != KindEndOfStream {
		r.VideoBytes += u.size()
	}
	r.Units = append(r.Units, u)
}

func (r *Result) add(err *model.Error) { r.Findings = append(r.Findings, err) }

func (r *Result) finish() {
	model.SortErrors(r.Findings)
}
