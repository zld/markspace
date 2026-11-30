package rtp

import (
	"sort"

	"mediarc/internal/media"
)

// LossRange describes a contiguous run of missing sequence numbers. It is a
// half-open interval [FromExt, ToExt) on the extended-sequence axis.
type LossRange struct {
	SSRC      uint32
	FromExt   uint64
	ToExt     uint64
	Count     int
	LateCount int   // slots whose packets arrived after window expiry
	StepTicks int64 // decidable per-packet timestamp step, 0 when undecidable
	Recovered bool  // true when both seq and timestamp boundaries are decidable
	Reason    string
}

// RecoveryReport summarizes end-of-stream recovery for one SSRC.
type RecoveryReport struct {
	SSRC   uint32
	Losses []LossRange
	Metrics
}

// Finalize closes a reorder buffer. Remaining in-order packets are committed,
// then every sequence hole is classified: a hole is recoverable only when the
// timestamp delta across it is an exact multiple of the sequence distance, so
// each missing slot has a decidable timestamp. No media payload is ever
// synthesized; recovered ranges are recorded once and cannot be repeated.
func Finalize(b *ReorderBuffer) (*RecoveryReport, error) {
	if b == nil {
		return &RecoveryReport{}, nil
	}
	if !b.initialized {
		return &RecoveryReport{Metrics: b.safeMetrics()}, nil
	}

	// Flush every packet still pending, ordered by extended sequence, so the
	// committed slice is one strictly increasing run and each hole appears
	// exactly once as a discontinuity between adjacent packets.
	keys := make([]uint64, 0, len(b.pending))
	for k := range b.pending {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, k := range keys {
		pkt := b.pending[k]
		if pkt.ExtSeq < b.nextSeq {
			continue // already handled by an earlier expiry/drain cycle
		}
		if pkt.ExtSeq > b.nextSeq {
			// Advancing the frontier across never-delivered slots: leave the
			// discontinuity for hole classification below.
			b.nextSeq = pkt.ExtSeq
		}
		b.committed = append(b.committed, pkt)
		b.nextSeq = pkt.ExtSeq + 1
	}
	b.pending = map[uint64]*Packet{}

	committed := b.committed
	rep := &RecoveryReport{SSRC: b.ssrc}
	seenRanges := make(map[uint64]bool)

	for i := 1; i < len(committed); i++ {
		prev, cur := committed[i-1], committed[i]
		if cur.ExtSeq == prev.ExtSeq+1 {
			continue // contiguous, no hole
		}
		if cur.ExtSeq <= prev.ExtSeq {
			return nil, media.NewErrorAt(media.StageTransform, media.CodeCorruptHeader,
				0, cur.SrcOffset, "committed packets are not in sequence order")
		}
		lr := LossRange{
			SSRC:    b.ssrc,
			FromExt: prev.ExtSeq + 1,
			ToExt:   cur.ExtSeq,
			Count:   int(cur.ExtSeq - prev.ExtSeq - 1),
		}
		if seenRanges[lr.FromExt] {
			continue // a range is accounted exactly once
		}
		seenRanges[lr.FromExt] = true

		for ext := lr.FromExt; ext < lr.ToExt; ext++ {
			if b.lateSeqs[ext] {
				lr.LateCount++
			}
		}

		seqDist := int64(cur.ExtSeq - prev.ExtSeq)
		tsDelta := cur.Timestamp - prev.Timestamp
		decidable := seqDist > 0 && tsDelta >= 0 && tsDelta%seqDist == 0
		switch {
		case decidable && lr.LateCount == 0:
			lr.StepTicks = tsDelta / seqDist
			lr.Recovered = true
			lr.Reason = "seq and timestamp boundaries decidable"
			b.metrics.Recovered += lr.Count
		case decidable:
			// Absent slots are recoverable; slots whose packets arrived late
			// stay counted as loss per the window-late rule.
			lr.StepTicks = tsDelta / seqDist
			lr.Recovered = true
			lr.Reason = "boundaries decidable except late arrivals"
			b.metrics.Recovered += lr.Count - lr.LateCount
			b.metrics.Lost += lr.LateCount
		default:
			lr.Recovered = false
			lr.Reason = "timestamp boundaries not derivable; gap retained"
			b.metrics.Gaps += lr.Count - lr.LateCount
			b.metrics.Lost += lr.Count
		}
		rep.Losses = append(rep.Losses, lr)
	}

	rep.Metrics = b.metrics
	return rep, nil
}

func (b *ReorderBuffer) safeMetrics() Metrics {
	if b == nil {
		return Metrics{}
	}
	return b.metrics
}
