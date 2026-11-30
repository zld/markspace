// Package model implements a reusable local MP4/MOV media kernel:
// demultiplexing, explicit track mapping, lossless sample-preserving
// remuxing, manifests, atomic state commit, crash recovery and RTP metadata.
package model

import "fmt"

// Stable fault codes. They never change between releases so that operators
// and tests can match on them.
const (
	CodeOK                = "E_OK"
	CodeIO                = "E_IO"
	CodeTruncatedBox      = "E_TRUNCATED_BOX"
	CodeBadBox            = "E_BAD_BOX"
	CodeBoxTooDeep        = "E_BOX_TOO_DEEP"
	CodeFileTooLarge      = "E_FILE_TOO_LARGE"
	CodeSampleTable       = "E_SAMPLE_TABLE"
	CodeUnsupportedCodec  = "E_UNSUPPORTED_CODEC"
	CodeMissingTrack      = "E_MISSING_TRACK"
	CodeDuplicateTarget   = "E_DUPLICATE_TARGET"
	CodeTimescaleOverflow = "E_TIMESCALE_OVERFLOW"
	CodeHashMismatch      = "E_HASH_MISMATCH"
	CodeStateCorrupt      = "E_STATE_CORRUPT"
	CodePathTraversal     = "E_PATH_TRAVERSAL"
	CodeManifestMismatch  = "E_MANIFEST_MISMATCH"
)

// Processing stages reported together with every fault.
const (
	StageRead    = "read"
	StageDemux   = "demux"
	StageMapping = "mapping"
	StageRemux   = "remux"
	StagePublish = "publish"
	StageCommit  = "commit"
	StageRecover = "recover"
	StageInspect = "inspect"
)

// Fault is the only structured error type produced by the kernel. It carries
// a stable code, the pipeline stage and a byte offset that points at the
// offending location inside the input (0 when not applicable).
type Fault struct {
	Code    string `json:"code"`
	Stage   string `json:"stage"`
	Offset  int64  `json:"offset"`
	TrackID uint32 `json:"track_id,omitempty"`
	Message string `json:"message"`
}

func (f *Fault) Error() string {
	if f.TrackID != 0 {
		return fmt.Sprintf("%s at stage=%s offset=%d track=%d: %s",
			f.Code, f.Stage, f.Offset, f.TrackID, f.Message)
	}
	return fmt.Sprintf("%s at stage=%s offset=%d: %s",
		f.Code, f.Stage, f.Offset, f.Message)
}

// NewFault builds a Fault.
func NewFault(code, stage string, offset int64, format string, args ...any) *Fault {
	return &Fault{
		Code:    code,
		Stage:   stage,
		Offset:  offset,
		Message: fmt.Sprintf(format, args...),
	}
}

// WithTrack annotates the fault with the failing track id.
func (f *Fault) WithTrack(id uint32) *Fault {
	f.TrackID = id
	return f
}

// AsFault extracts a *Fault from err or returns nil.
func AsFault(err error) *Fault {
	if err == nil {
		return nil
	}
	if f, ok := err.(*Fault); ok {
		return f
	}
	return nil
}
