package pipeline

import (
	"os"

	"media-check/internal/codec"
	"media-check/internal/fault"
	"media-check/internal/index"
)

// ProbeReport is the outcome of probing one raw stream.
type ProbeReport struct {
	Codec     codec.Kind
	Size      int64
	Units     int
	Keyframes int
	Err       error
	Code      fault.Code
	Offset    int64
	Detail    string
}

// ProbeFile parses a raw elementary stream and, on failure, reports the first
// offending byte with a stable code. maxBytes of zero selects the default
// input limit.
func ProbeFile(path, codecName string, maxBytes int64) (*ProbeReport, error) {
	kind, err := codec.ParseKind(codecName)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.Wrap(fault.CodeUsage, fault.OffsetUnknown, err, "read %s", path)
	}
	rep := &ProbeReport{Codec: kind, Size: int64(len(data)), Offset: fault.OffsetUnknown}
	limit := codec.Limit{MaxBytes: maxBytes}
	st, err := codec.Parse(data, kind, limit)
	if err != nil {
		fe, ok := fault.From(err)
		if !ok {
			return nil, err
		}
		rep.Err = err
		rep.Code = fe.Code
		rep.Offset = fe.Offset
		rep.Detail = fe.Detail
		return rep, nil
	}
	rep.Units = len(st.Units)
	rep.Keyframes = len(st.Keyframes())
	ix := index.Build(st)
	if err := index.Validate(ix, st); err != nil {
		fe, _ := fault.From(err)
		rep.Err = err
		rep.Code = fault.CodeOf(err)
		rep.Offset = fe.Offset
		rep.Detail = fe.Detail
	}
	return rep, nil
}
