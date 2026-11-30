// Package ebml performs byte-level scanning of Matroska/WebM-like EBML
// streams. Every reported structure carries its raw file offset so that
// downstream stages can always explain where an anomaly was found.
package ebml

import (
	"errors"
	"fmt"
)

// Known Matroska/WebM element identifiers used by the kernel. The parser is
// not a full spec implementation: it only needs the elements that frame
// tracks, clusters and audio blocks.
const (
	IDEBMLHeader     uint32 = 0x1A45DFA3
	IDSegment        uint32 = 0x18538067
	IDSeekHead       uint32 = 0x114D9B74
	IDInfo           uint32 = 0x1549A966
	IDTracks         uint32 = 0x1654AE6B
	IDTrackEntry     uint32 = 0xAE
	IDTrackNumber    uint32 = 0xD7
	IDTrackUID       uint32 = 0x73C5
	IDTrackType      uint32 = 0x83
	IDAudio          uint32 = 0xE1
	IDSamplingFreq   uint32 = 0xB5
	IDChannels       uint32 = 0x9F
	IDBitDepth       uint32 = 0x6264
	IDCodecID        uint32 = 0x86
	IDName           uint32 = 0x536E
	IDCluster        uint32 = 0x1F43B675
	IDTimecode       uint32 = 0xE7
	IDSimpleBlock    uint32 = 0xA3
	IDBlock          uint32 = 0xA1
	IDTimestampScale uint32 = 0x2AD7B1
	IDMuxingApp      uint32 = 0x4D80
	IDWritingApp     uint32 = 0x5741
	IDDuration       uint32 = 0x4489
	IDSegmentInfo    uint32 = 0x1549A966
	// IDMaterialUID is a private-range (40xx..4Fxx) element used by the
	// kernel's own fixtures to label a material independently of its path.
	IDMaterialUID uint32 = 0x4D43
	// IDMetadataFingerprint carries a deterministic metadata digest.
	IDMetadataFingerprint uint32 = 0x4D44
	// IDContainerFingerprint carries a deterministic container digest.
	IDContainerFingerprint uint32 = 0x4D45
)

// MaxVINTWidth is the EBML ceiling for a single VINT (8 octets).
const MaxVINTWidth = 8

// Element describes one scanned EBML element header and its boundaries.
type Element struct {
	ID          uint32
	Size        uint64
	UnknownSize bool
	HeaderOff   int64 // offset of the first ID byte
	IDWidth     int
	SizeWidth   int
	BodyOff     int64 // first payload byte
	BodyEnd     int64 // exclusive end; -1 when unknown
}

// HeaderLen is the total header length in bytes.
func (e *Element) HeaderLen() int { return e.IDWidth + e.SizeWidth }

// Contains reports whether off lies inside the element payload. Unknown-size
// elements contain every offset at or after their body.
func (e *Element) Contains(off int64) bool {
	if off < e.BodyOff {
		return false
	}
	if e.UnknownSize {
		return true
	}
	return off < e.BodyEnd
}

// Path is a chain of element IDs from the stream root to an element.
type Path []uint32

func (p Path) String() string {
	b := make([]byte, 0, len(p)*11)
	for i, id := range p {
		if i > 0 {
			b = append(b, '/')
		}
		b = append(b, fmt.Sprintf("%08X", id)...)
	}
	return string(b)
}

// Stable error codes. They are part of the report contract and must not be
// renumbered.
const (
	CodeOK              = "MC-OK"
	CodeTruncatedVINT   = "MC-EBML-001" // VINT header runs past parent/EOF
	CodeIllegalVINT     = "MC-EBML-002" // all data bits zero or width > 8
	CodeOutOfBounds     = "MC-EBML-003" // declared size crosses a parent boundary
	CodeTruncatedBody   = "MC-EBML-004" // payload runs past parent/EOF
	CodeUnknownBoundary = "MC-EBML-005" // unknown-size element has no legal end
	CodeMissingTimecode = "MC-EBML-006" // block without resolvable timestamp
	CodeDuplicateBlock  = "MC-EBML-007" // same track/timecode/sequence repeats
	CodeBadBlock        = "MC-EBML-008" // block payload too short to parse
	CodeBudgetExceeded  = "MC-BUDGET-001"
	CodePathUnsafe      = "MC-IO-001"
	CodeIOFailure       = "MC-IO-002"
	CodeInvariant       = "MC-INV-001"
	CodeThresholdMiss   = "MC-VAL-001"
	CodeCacheStale      = "MC-CACHE-001"
)

// MediaError is the shared error structure used by every stage.
type MediaError struct {
	Code        string
	Stage       string
	Offset      int64 // -1 when not byte-anchored
	Path        Path
	Recoverable bool
	Detail      string
}

func (e *MediaError) Error() string {
	off := e.Offset
	return fmt.Sprintf("%s stage=%s offset=%d path=%s recoverable=%t: %s",
		e.Code, e.Stage, off, e.Path, e.Recoverable, e.Detail)
}

// NewError builds a MediaError. The Path is always non-nil (empty at the
// stream root) so reports can render it uniformly.
func NewError(code, stage string, off int64, p Path, recoverable bool, format string, args ...any) *MediaError {
	if p == nil {
		p = Path{}
	}
	return &MediaError{
		Code: code, Stage: stage, Offset: off, Path: append(Path{}, p...),
		Recoverable: recoverable, Detail: fmt.Sprintf(format, args...),
	}
}

// AsMediaError extracts a *MediaError from err, if present.
func AsMediaError(err error) (*MediaError, bool) {
	var me *MediaError
	if errors.As(err, &me) {
		return me, true
	}
	return nil, false
}

// VINTResult is a decoded variable-length integer.
type VINTResult struct {
	Value   uint64
	Width   int
	Unknown bool // all data bits set: unknown-length marker
	Raw     []byte
}

// DecodeVINT reads one EBML VINT from buf starting at index pos.
//
// EBML VINT: the first zero bit marks the width; remaining bits carry the
// value. A value whose data bits are all 1 is the reserved "unknown" marker.
func DecodeVINT(buf []byte, pos int64) (VINTResult, error) {
	if pos >= int64(len(buf)) {
		return VINTResult{}, fmt.Errorf("vint starts past buffer end")
	}
	first := buf[pos]
	width := 0
	for i := 7; i >= 0; i-- {
		if first&(1<<uint(i)) != 0 {
			width = 8 - i
			break
		}
	}
	if width == 0 {
		return VINTResult{}, fmt.Errorf("illegal vint length marker at %d", pos)
	}
	if width > MaxVINTWidth {
		return VINTResult{}, fmt.Errorf("vint width %d exceeds %d", width, MaxVINTWidth)
	}
	end := pos + int64(width)
	if end > int64(len(buf)) {
		return VINTResult{}, fmt.Errorf("truncated vint at %d (need %d bytes)", pos, width)
	}
	raw := make([]byte, width)
	copy(raw, buf[pos:end])
	val := uint64(first) & (uint64(1)<<uint(8-width) - 1)
	for i := 1; i < width; i++ {
		val = val<<8 | uint64(buf[pos+int64(i)])
	}
	// Unknown marker (EBML spec): every octet of the VINT is 0xFF. Compare
	// against the raw octets so the width-marker bit is included for w == 1.
	unknown := true
	for _, b := range raw {
		if b != 0xFF {
			unknown = false
			break
		}
	}
	return VINTResult{Value: val, Width: width, Unknown: unknown, Raw: raw}, nil
}

// DecodeVINTAtWidth decodes a VINT whose width is already known from context
// (e.g. an element ID followed by an all-0xFF size marker). It validates the
// width marker instead of re-deriving it from the leading bit.
func DecodeVINTAtWidth(buf []byte, pos int64, width int) (VINTResult, error) {
	if width < 1 || width > MaxVINTWidth {
		return VINTResult{}, fmt.Errorf("vint width %d out of range", width)
	}
	end := pos + int64(width)
	if end > int64(len(buf)) {
		return VINTResult{}, fmt.Errorf("truncated vint at %d (need %d bytes)", pos, width)
	}
	raw := make([]byte, width)
	copy(raw, buf[pos:end])
	val := uint64(raw[0]) & (uint64(1)<<uint(8-width) - 1)
	for i := 1; i < width; i++ {
		val = val<<8 | uint64(raw[i])
	}
	unknown := true
	for _, b := range raw {
		if b != 0xFF {
			unknown = false
			break
		}
	}
	return VINTResult{Value: val, Width: width, Unknown: unknown, Raw: raw}, nil
}

// EncodeVINTWidth encodes value with an explicit width (1..8). The unknown
// marker is written when unknown is true: every octet set to 0xFF.
func EncodeVINTWidth(value uint64, width int, unknown bool) []byte {
	out := make([]byte, width)
	if unknown {
		for i := range out {
			out[i] = 0xFF
		}
		return out
	}
	// Low octets take the value verbatim; the first octet keeps only its
	// (8-width) data bits and sets the width marker.
	for i := width - 1; i >= 1; i-- {
		out[i] = byte(value)
		value >>= 8
	}
	out[0] = byte(value) | 1<<uint(8-width)
	return out
}

// vintMax returns the largest representable (non-reserved) value at width w.
func vintMax(w int) uint64 { return (uint64(1) << uint(8*w-w)) - 2 }

// EncodeVINT picks the smallest width that holds value. Values beyond the
// width-8 ceiling are emitted as the unknown marker.
func EncodeVINT(value uint64) []byte {
	for w := 1; w <= MaxVINTWidth; w++ {
		if value <= vintMax(w) {
			return EncodeVINTWidth(value, w, false)
		}
	}
	return EncodeVINTWidth(0, MaxVINTWidth, true)
}

// EncodeElementID returns the canonical big-endian ID bytes. EBML class IDs
// are VINTs with a fixed width implied by the leading marker bit:
// 0x80..0xFF (1 byte), 0x4000..0x7FFF (2), 0x200000..0x3FFFFF (3),
// 0x10000000..0x1FFFFFFF (4).
func EncodeElementID(id uint32) []byte {
	switch {
	case id >= 0x10000000:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	case id >= 0x200000:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	case id >= 0x4000:
		return []byte{byte(id >> 8), byte(id)}
	default:
		return []byte{byte(id)}
	}
}

// DecodeElementID decodes an ID VINT; it must not be an unknown marker.
func DecodeElementID(buf []byte, pos int64) (uint32, int, error) {
	v, err := DecodeVINT(buf, pos)
	if err != nil {
		return 0, 0, err
	}
	var id uint32
	for _, b := range v.Raw {
		id = id<<8 | uint32(b)
	}
	return id, v.Width, nil
}
