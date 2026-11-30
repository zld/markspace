// Package ingest parses self-generated MXF KLV, MP4 box, event and RTP
// records. Every parser enforces length and boundary limits, records damage
// with a stable error code and byte offset, and recovers at the next record.
package ingest

import "fmt"

// Stable error codes. They are part of the output contract and must never
// change meaning; new codes may only be appended.
const (
	CodeOK               = "OK"
	CodeTruncated        = "TRUNCATED"           // record ends before declared length
	CodeLengthOutOfRange = "LENGTH_OUT_OF_RANGE" // declared length exceeds limit
	CodeBadBER           = "BAD_BER_LENGTH"      // malformed KLV BER length
	CodeBadBoxType       = "BAD_BOX_TYPE"        // MP4 box type not printable
	CodeBadRTP           = "BAD_RTP_PACKET"      // RTP unmarshal failure
	CodeBadEvent         = "BAD_EVENT_RECORD"    // event record malformed
	CodeResync           = "RESYNC_SKIP"         // bytes skipped while resyncing
	CodeColorAmbiguous   = "COLOR_AMBIGUOUS"     // conflicting color, no policy
	CodeInfeasible       = "INFEASIBLE"          // no candidate fits budget/gate
	CodeValidation       = "VALIDATION_FAILED"   // independent validation reject
	CodeTaskFailed       = "TASK_FAILED"         // worker task failure
)

// Limits protect against unbounded allocation and integer overflow. They are
// deliberately small because the tool only reads self-generated fixtures.
const (
	MaxFileSize   = 8 << 20 // 8 MiB per input file
	MaxKLVLength  = 1 << 20 // 1 MiB per KLV value
	MaxBoxLength  = 1 << 20 // 1 MiB per MP4 box
	MaxRTPRecords = 1 << 16
	MaxWorkers    = 32
)

// Damage describes one recoverable parse problem. Offset is the byte offset in
// the source stream where the problem starts.
type Damage struct {
	Code   string `json:"code"`
	Offset int64  `json:"offset"`
	Detail string `json:"detail"`
}

func (d Damage) String() string {
	return fmt.Sprintf("%s@%d(%s)", d.Code, d.Offset, d.Detail)
}

// Error carries the stable code plus source offset through the pipeline.
type Error struct {
	Code   string
	Offset int64
	Msg    string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s at offset %d: %s", e.Code, e.Offset, e.Msg)
}

// NewError builds a coded error.
func NewError(code string, offset int64, format string, args ...any) *Error {
	return &Error{Code: code, Offset: offset, Msg: fmt.Sprintf(format, args...)}
}
