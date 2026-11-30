package rtpin

import (
	"sort"

	"mediakernel/internal/fault"
)

// Interval is a half-open byte range [Start, End).
type Interval struct {
	Start uint64
	End   uint64
}

// ReorderBuffer reassembles segments by their file offset.
//
// Segments are de-duplicated by (offset, length), released in contiguous
// offset order through Committed(), and never fabricated: a hole is reported
// by FirstMissing instead of being filled. The adaptive window is advisory
// only — shrinking it never touches already committed data.
type ReorderBuffer struct {
	totalSize  uint64 // expected reassembled object size, 0 = unknown
	next       uint64 // next contiguous offset expected
	pending    map[uint64]*Segment
	est        *Estimator
	maxPending int
	committed  []*Segment // drainable output queue
	released   []*Segment // every segment ever released, in offset order
}

// NewReorderBuffer builds a buffer. totalSize is the expected object length
// and may be zero when unknown; maxPending bounds memory for hostile traces.
func NewReorderBuffer(totalSize uint64, maxPending int) *ReorderBuffer {
	if maxPending <= 0 {
		maxPending = 1 << 20
	}
	return &ReorderBuffer{
		totalSize:  totalSize,
		pending:    make(map[uint64]*Segment),
		est:        NewEstimator(),
		maxPending: maxPending,
	}
}

// PushResult reports what happened to one pushed segment.
type PushResult struct {
	Duplicate bool       // an identical (offset,length) segment was already seen
	Committed []*Segment // newly released segments, in contiguous offset order
}

// Push inserts a segment. Duplicates are accepted exactly once. Whenever the
// insertion lets contiguous data advance, the released segments are returned
// (and also queued for Committed).
func (rb *ReorderBuffer) Push(seg *Segment) (*PushResult, error) {
	if seg == nil {
		return nil, fault.New(fault.CodeBadArgument, "nil segment")
	}
	length := uint64(len(seg.Data()))
	if rb.totalSize > 0 && (seg.Offset >= rb.totalSize || seg.Offset+length > rb.totalSize) {
		return nil, fault.New(fault.CodeBadArgument,
			"segment [%d,+%d) exceeds object size %d", seg.Offset, length, rb.totalSize).
			AtOffset(int64(seg.Offset))
	}
	rb.est.Observe(seg)
	if _, ok := rb.pending[seg.Offset]; ok {
		return &PushResult{Duplicate: true}, nil
	}
	// Already released offsets are duplicates too.
	if seg.Offset < rb.next {
		return &PushResult{Duplicate: true}, nil
	}
	if len(rb.pending) >= rb.maxPending {
		return nil, fault.New(fault.CodeLimitExceeded,
			"reorder buffer full (%d pending)", rb.maxPending)
	}
	rb.pending[seg.Offset] = seg

	var released []*Segment
	for {
		nxt, ok := rb.pending[rb.next]
		if !ok {
			break
		}
		delete(rb.pending, rb.next)
		released = append(released, nxt)
		rb.committed = append(rb.committed, nxt)
		rb.released = append(rb.released, nxt)
		rb.next += uint64(len(nxt.Data()))
	}
	return &PushResult{Committed: released}, nil
}

// Committed drains and returns every segment released since the last call.
func (rb *ReorderBuffer) Committed() []*Segment {
	out := rb.committed
	rb.committed = nil
	return out
}

// NextOffset returns the first contiguous offset not yet released.
func (rb *ReorderBuffer) NextOffset() uint64 { return rb.next }

// Complete reports whether the full object has been reassembled.
func (rb *ReorderBuffer) Complete() bool {
	return rb.totalSize > 0 && rb.next >= rb.totalSize
}

// FirstMissing returns the first hole as a half-open interval: from the next
// expected offset up to the lowest pending segment after it. When nothing is
// missing it returns nil.
func (rb *ReorderBuffer) FirstMissing() *Interval {
	if rb.Complete() || len(rb.pending) == 0 {
		return nil
	}
	var offs []uint64
	for o := range rb.pending {
		if o > rb.next {
			offs = append(offs, o)
		}
	}
	if len(offs) == 0 {
		// No pending segment after the hole: it extends to the object end.
		if rb.totalSize <= rb.next {
			return nil
		}
		return &Interval{Start: rb.next, End: rb.totalSize}
	}
	sort.Slice(offs, func(i, j int) bool { return offs[i] < offs[j] })
	return &Interval{Start: rb.next, End: offs[0]}
}

// WindowNanos returns the current adaptive reorder wait window.
func (rb *ReorderBuffer) WindowNanos() int64 { return rb.est.WindowNanos() }

// BandwidthBps returns the smoothed bandwidth estimate in bytes/second.
func (rb *ReorderBuffer) BandwidthBps() float64 { return rb.est.BandwidthBps() }

// Reassemble concatenates every released segment into the object bytes. It
// must only be called once Complete() is true; gaps are never fabricated.
func (rb *ReorderBuffer) Reassemble() ([]byte, error) {
	if !rb.Complete() {
		miss := rb.FirstMissing()
		if miss == nil {
			return nil, fault.New(fault.CodeMissingSegment,
				"reassembly incomplete at offset %d", rb.next).AtOffset(int64(rb.next))
		}
		return nil, fault.New(fault.CodeMissingSegment,
			"missing interval [%d,%d)", miss.Start, miss.End).AtOffset(int64(miss.Start))
	}
	out := make([]byte, 0, rb.totalSize)
	var expect uint64
	for _, seg := range rb.released {
		if seg.Offset != expect {
			return nil, fault.New(fault.CodeMissingSegment,
				"gap at offset %d, want %d", expect, seg.Offset).AtOffset(int64(expect))
		}
		out = append(out, seg.Data()...)
		expect += uint64(len(seg.Data()))
	}
	if uint64(len(out)) != rb.totalSize {
		return nil, fault.New(fault.CodeMissingSegment,
			"reassembled %d bytes, want %d", len(out), rb.totalSize)
	}
	return out, nil
}
