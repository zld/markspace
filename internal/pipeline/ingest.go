package pipeline

import (
	"bytes"

	"mediakernel/internal/dag"
	"mediakernel/internal/fault"
	"mediakernel/internal/rtpin"
)

// runIngest reorders trace envelopes and reassembles the container bytes.
// With no trace it is a passthrough over the directly supplied object, which
// keeps the DAG shape identical for both transport and file entry points.
func runIngest(cfg Config) (dag.NodeResult, error) {
	if cfg.Trace == nil {
		out := append([]byte(nil), cfg.Object...)
		return dag.NodeResult{
			Summary: digestBytes(out),
			Outputs: map[string][]byte{"object": out},
		}, nil
	}
	segments, err := rtpin.ReadAll(bytes.NewReader(cfg.Trace))
	if err != nil {
		return dag.NodeResult{}, err
	}
	if len(segments) == 0 {
		return dag.NodeResult{}, fault.New(fault.CodeEmptyInput, "trace has no envelopes")
	}
	// Total size is the highest (offset+length) among all arrivals.
	var total uint64
	for _, seg := range segments {
		if end := seg.Offset + uint64(len(seg.Data())); end > total {
			total = end
		}
	}
	rb := rtpin.NewReorderBuffer(total, cfg.MaxPending)
	for _, seg := range segments {
		if _, err := rb.Push(seg); err != nil {
			return dag.NodeResult{}, err
		}
	}
	if !rb.Complete() {
		miss := rb.FirstMissing()
		if miss == nil {
			return dag.NodeResult{}, fault.New(fault.CodeMissingSegment,
				"incomplete reassembly at offset %d", rb.NextOffset())
		}
		return dag.NodeResult{}, fault.New(fault.CodeMissingSegment,
			"first missing interval [%d,%d)", miss.Start, miss.End).
			AtOffset(int64(miss.Start))
	}
	out, err := rb.Reassemble()
	if err != nil {
		return dag.NodeResult{}, err
	}
	if cfg.Object != nil && digestBytes(out) != digestBytes(cfg.Object) {
		return dag.NodeResult{}, fault.New(fault.CodeChecksumMismatch,
			"reassembled object differs from reference input")
	}
	return dag.NodeResult{
		Summary: digestBytes(out),
		Outputs: map[string][]byte{"object": out},
	}, nil
}
