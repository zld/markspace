// Package bitstream scans raw H.264, H.265 and AV1 bitstreams without decoding
// them. Scanning resumes only at boundaries that can be confirmed after
// damage, and every defect is reported as a byte range.
package bitstream

// Scan limits keep a hostile asset from exhausting memory. A single unit that
// declares itself larger than MaxUnitLen is rejected as an illegal length
// rather than allocated.
const (
	// MaxScanBytes caps how much of an asset one scan will walk.
	MaxScanBytes = 64 << 20
	// MaxUnitLen caps a single NAL or OBU payload.
	MaxUnitLen = 16 << 20
	// MaxUnits caps the number of units retained from one stream.
	MaxUnits = 1 << 20
)

// Codec is the raw stream syntax being scanned.
type Codec string

const (
	CodecH264 Codec = "h264"
	CodecH265 Codec = "h265"
	CodecAV1  Codec = "av1"
)

// Unit is one NAL unit or OBU with its exact byte extent in the source.
type Unit struct {
	// Index is the ordinal in scan order.
	Index int `json:"index"`
	// Type is the NAL unit type or OBU type.
	Type int `json:"type"`
	// TypeName is a human-readable name for Type.
	TypeName string `json:"type_name"`
	// Start and End are the half-open extent of the whole unit including its
	// start code or OBU header.
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	// HeaderLen is the size of the start code plus NAL header, or the OBU
	// header plus extension bytes.
	HeaderLen int `json:"header_len"`
	// PayloadStart is the first payload byte after the header.
	PayloadStart int64 `json:"payload_start"`
	// Keyframe reports whether the unit is an intra-coded frame start.
	Keyframe bool `json:"keyframe"`
	// Complete is false when the unit runs past the end of the scanned data.
	Complete bool `json:"complete"`
	// SliceHeaderComplete is false when the slice header needed to classify a
	// picture was cut off.
	SliceHeaderComplete bool `json:"slice_header_complete"`
	// FirstSlice reports whether this NAL/OBU begins a new picture (a "picture
	// start" unit). Used to count frames without decoding.
	FirstSlice bool `json:"-"`
}
