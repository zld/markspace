// Package timeline merges per-track RTP streams, calibrated by RTCP, onto one
// shared nanosecond timeline. Manifest and fragment comparisons are expressed
// against this timeline so audio and video boundaries can be related.
package timeline

import (
	"encoding/binary"
	"sort"

	"regress/internal"
	ing "regress/internal/rtp"
)

// TrackInput is one track's reordered packets plus its RTCP mapping and the
// reorder gaps still missing from the stream.
type TrackInput struct {
	Name    string
	SSRC    uint32
	Rate    core.Rational
	Mapping ing.ClockMapping
	Packets []ing.Packet
	Gaps    []ing.Gap
}

// TimedPacket is one RTP packet placed on the shared timeline.
type TimedPacket struct {
	ExtSeq   uint64
	RTPTS    uint32
	Nanos    int64 // timeline-relative, zero at the earliest stream instant
	Duration int64 // to the next packet, or the previous delta for the last
	Marker   bool
	Offset   int64
}

// TimedGap is a reorder gap expressed as a time range. StartNanos is the
// instant of the last packet before the gap and EndNanos that of the first
// packet after it.
type TimedGap struct {
	StartNanos int64
	EndNanos   int64
	StartSeq   uint64
	EndSeq     uint64
	Packets    uint64
}

// TrackTiming is one track on the shared timeline.
type TrackTiming struct {
	Name       string
	SSRC       uint32
	Rate       core.Rational
	Origin     int64 // RTCP origin on the absolute timeline
	Packets    []TimedPacket
	Gaps       []TimedGap
	FirstNanos int64
	LastNanos  int64
	Duration   int64
}

// Timeline is the merged result. BaseNanos is the earliest first-packet
// instant observed across tracks; packet times are reported relative to it,
// so the earliest media starts at 0.
type Timeline struct {
	BaseNanos int64
	Tracks    []TrackTiming
	Duration  int64
}

// Merge calibrates each track with its RTCP mapping and aligns the tracks on
// a common origin. It reports stable errors for unusable timebases, tracks
// with no RTCP association, mismatched clocks, and timestamps that move
// backwards.
func Merge(inputs []TrackInput) (*Timeline, error) {
	if len(inputs) == 0 {
		return &Timeline{}, nil
	}
	order := make([]int, len(inputs))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		return inputs[order[a]].Name < inputs[order[b]].Name
	})

	type prepared struct {
		in     TrackInput
		abs    []int64
		seqs   []uint64
		origin int64
	}
	preps := make([]prepared, 0, len(inputs))
	var base int64
	baseSet := false

	for _, idx := range order {
		in := inputs[idx]
		if !in.Rate.Valid() {
			return nil, core.NewError(core.CodeTimebaseInvalid, core.PhaseTimeline,
				"track %q has an invalid clock rate", in.Name)
		}
		if !in.Mapping.Rate.Valid() {
			return nil, core.NewError(core.CodeRTCPUnassociated, core.PhaseTimeline,
				"track %q SSRC %d has no RTCP clock mapping", in.Name, in.SSRC)
		}
		if !in.Rate.Equal(in.Mapping.Rate) {
			return nil, core.NewError(core.CodeTimebaseInvalid, core.PhaseTimeline,
				"track %q clock %s disagrees with RTCP clock %s", in.Name, in.Rate, in.Mapping.Rate)
		}
		abs := make([]int64, len(in.Packets))
		seqs := make([]uint64, len(in.Packets))
		var prev int64
		prevSet := false
		for i, p := range in.Packets {
			ns, err := in.Mapping.RTPToNanos(p.RTPTS)
			if err != nil {
				return nil, err
			}
			if prevSet && ns < prev {
				return nil, core.NewError(core.CodeTimebaseInvalid, core.PhaseTimeline,
					"track %q packet at offset %d maps before the previous packet", in.Name, p.Offset).
					WithOffset(p.Offset)
			}
			abs[i] = ns
			seqs[i] = p.ExtSeq
			prev, prevSet = ns, true
		}
		if len(abs) > 0 && (!baseSet || abs[0] < base) {
			base = abs[0]
			baseSet = true
		}
		preps = append(preps, prepared{in: in, abs: abs, seqs: seqs, origin: in.Mapping.OriginNanos})
	}

	tl := &Timeline{BaseNanos: base}
	for _, pr := range preps {
		n := len(pr.abs)
		tt := TrackTiming{
			Name:   pr.in.Name,
			SSRC:   pr.in.SSRC,
			Rate:   pr.in.Rate,
			Origin: pr.origin,
			Packets: make([]TimedPacket, n),
		}
		for i := 0; i < n; i++ {
			p := pr.in.Packets[i]
			dur := int64(0)
			switch {
			case i+1 < n:
				dur = pr.abs[i+1] - pr.abs[i]
			case n > 1:
				dur = pr.abs[n-1] - pr.abs[n-2]
			}
			tt.Packets[i] = TimedPacket{
				ExtSeq:   p.ExtSeq,
				RTPTS:    p.RTPTS,
				Nanos:    pr.abs[i] - base,
				Duration: dur,
				Marker:   p.Marker,
				Offset:   p.Offset,
			}
		}
		tt.Gaps = projectGaps(pr.in.Gaps, pr.seqs, pr.abs, base)
		if n > 0 {
			tt.FirstNanos = tt.Packets[0].Nanos
			tt.LastNanos = tt.Packets[n-1].Nanos + tt.Packets[n-1].Duration
		}
		tt.Duration = tt.LastNanos - tt.FirstNanos
		if tt.LastNanos > tl.Duration {
			tl.Duration = tt.LastNanos
		}
		tl.Tracks = append(tl.Tracks, tt)
	}
	return tl, nil
}

// projectGaps maps reorder gaps onto time using the received packets that
// border them. Packets are sorted by extended sequence; a gap before the
// first or after the last received packet is bounded by that edge.
func projectGaps(gaps []ing.Gap, seqs []uint64, abs []int64, base int64) []TimedGap {
	if len(gaps) == 0 || len(seqs) == 0 {
		return nil
	}
	out := make([]TimedGap, 0, len(gaps))
	for _, g := range gaps {
		// First packet with sequence beyond the gap.
		after := sort.Search(len(seqs), func(i int) bool { return seqs[i] > g.End })
		// Last packet with sequence before the gap.
		before := sort.Search(len(seqs), func(i int) bool { return seqs[i] >= g.Start }) - 1
		startNs := abs[0]
		endNs := abs[len(abs)-1]
		if before >= 0 {
			startNs = abs[before]
		}
		if after < len(abs) {
			endNs = abs[after]
		}
		out = append(out, TimedGap{
			StartNanos: startNs - base,
			EndNanos:   endNs - base,
			StartSeq:   g.Start,
			EndSeq:     g.End,
			Packets:    g.Count(),
		})
	}
	return out
}

// Track returns the timing for the named track.
func (t *Timeline) Track(name string) (TrackTiming, bool) {
	for _, tt := range t.Tracks {
		if tt.Name == name {
			return tt, true
		}
	}
	return TrackTiming{}, false
}

// PacketDurationNanos sums packet durations for a track, used for reported
// stream spans.
func PacketDurationNanos(tt TrackTiming) int64 { return tt.Duration }

// AnonymousSSRC is a stable SSRC label for diagnostics.
func AnonymousSSRC(ssrc uint32) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], ssrc)
	return string(b[:])
}
