// Package model defines the media descriptions and the stable error model
// shared by every subsystem. All time values outside parser-specific tick
// domains are expressed in nanoseconds.
package model

import "fmt"

// Stable error codes. Their string values are part of the contract: reports,
// tests and rerun summaries match on them, so they must never be reworded.
const (
	CodeOK = "OK"

	CodeMXFTruncatedKLV     = "ERR_MXF_TRUNCATED_KLV"
	CodeMXFBadKey           = "ERR_MXF_BAD_KEY"
	CodeMP4TruncatedBox     = "ERR_MP4_TRUNCATED_BOX"
	CodeMP4BadBox           = "ERR_MP4_BAD_BOX"
	CodeCropIllegal         = "ERR_CROP_ILLEGAL"
	CodeColorConflict       = "ERR_COLOR_CONFLICT"
	CodeTimestampWrapBroken = "ERR_TIMESTAMP_WRAP_BROKEN"
	CodeRTPConflictDup      = "ERR_RTP_CONFLICT_DUP"
	CodeRTPLossUnrecovered  = "ERR_RTP_LOSS_UNRECOVERED"
	CodeBoundaryDrift       = "ERR_BOUNDARY_DRIFT"
	CodeBudgetExceeded      = "ERR_BUDGET_EXCEEDED"
	CodeQualityGateFailed   = "ERR_QUALITY_GATE_FAILED"
)

// MediaError is the only error shape carried across subsystem boundaries.
// Offset is a byte offset for container errors and a packet position for
// transport errors; -1 means not applicable.
type MediaError struct {
	Code    string `json:"error_code"`
	Track   string `json:"track,omitempty"`
	Offset  int64  `json:"offset"`
	Message string `json:"message"`
}

func (e *MediaError) Error() string {
	if e.Track != "" {
		return fmt.Sprintf("%s track=%s offset=%d: %s", e.Code, e.Track, e.Offset, e.Message)
	}
	return fmt.Sprintf("%s offset=%d: %s", e.Code, e.Offset, e.Message)
}

// NewError builds a MediaError; offset -1 means the position is unknown.
func NewError(code, track string, offset int64, format string, args ...any) *MediaError {
	return &MediaError{
		Code:    code,
		Track:   track,
		Offset:  offset,
		Message: fmt.Sprintf(format, args...),
	}
}

// TrackKind enumerates the track families the fixture format can describe.
type TrackKind string

const (
	KindVideo TrackKind = "video"
	KindAudio TrackKind = "audio"
	KindData  TrackKind = "data"
)

// Rotation is clockwise rotation in degrees (0/90/180/270).
type Rotation int

// Crop is the crop rectangle in source pixels.
type Crop struct {
	X      uint32 `json:"x"`
	Y      uint32 `json:"y"`
	Width  uint32 `json:"width"`
	Height uint32 `json:"height"`
}

// ColorDesc is an NCLC-style colour description. The raw descriptor values are
// retained; resolution never rewrites them.
type ColorDesc struct {
	Tag       string `json:"tag"`
	Primaries uint16 `json:"primaries"`
	Transfer  uint16 `json:"transfer"`
	Matrix    uint16 `json:"matrix"`
	FullRange bool   `json:"full_range"`
}

// Sourced wraps a value together with the literal source that declared it
// (e.g. "mp4:tkhd", "mxf:klv:0x...") and the byte offset of that declaration.
type Sourced[T any] struct {
	Value  T      `json:"value"`
	Source string `json:"source"`
	Offset int64  `json:"offset"`
	Set    bool   `json:"set"`
}

// TrackDesc is the unified track description produced by both parsers.
type TrackDesc struct {
	ID            string            `json:"id"`
	Kind          TrackKind         `json:"kind"`
	Format        string            `json:"format"`
	Timescale     uint32            `json:"timescale"`
	ClockRate     uint32            `json:"clock_rate"`
	DurationTicks uint64            `json:"duration_ticks"`
	DurationNS    int64             `json:"duration_ns"`
	Width         uint32            `json:"width,omitempty"`
	Height        uint32            `json:"height,omitempty"`
	Rotation      Sourced[Rotation] `json:"rotation"`
	Crop          Sourced[Crop]     `json:"crop"`
	// Colors retains every colour declaration with its source. When the
	// declarations disagree, ColorUnresolved is set instead of overwriting.
	Colors          []Sourced[ColorDesc] `json:"colors,omitempty"`
	ColorUnresolved bool                 `json:"color_unresolved"`
	Errors          []*MediaError        `json:"errors,omitempty"`
}

// AddError appends a stable error to the track description.
func (t *TrackDesc) AddError(e *MediaError) {
	t.Errors = append(t.Errors, e)
}

// FirstError returns the first recorded error, or nil.
func (t *TrackDesc) FirstError() *MediaError {
	if len(t.Errors) == 0 {
		return nil
	}
	return t.Errors[0]
}
