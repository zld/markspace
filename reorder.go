package archive

import (
	"fmt"
	"sort"
)

// ReorderOptions tunes transport analysis. WaitWindow is how many later
// sequence positions must be observed before a hole is declared a loss burst;
// shorter trailing holes are left undecided rather than reported as missing.
type ReorderOptions struct {
	WaitWindow uint64
	ClockRate  uint32
}

// RTPStats is the stable transport summary printed by the demo and embedded in
// the manifest.
type RTPStats struct {
	Received   int
	Ordered    int
	Duplicates int
	Reordered  int
	Missing    int
	Bursts     int
}

// unwrap32 turns a 32-bit RTP timestamp into a monotonic 64-bit value. The
// 2^31 half-range rule detects wrap without assuming packet spacing.
type unwrap32 struct {
	init    bool
	highest int64
}

func (u *unwrap32) extend(ts uint32) int64 {
	v := int64(ts)
	if !u.init {
		u.init = true
		u.highest = v
		return v
	}
	base := u.highest &^ 0xFFFFFFFF
	v |= base
	if v < u.highest-0x80000000 {
		v += 1 << 32
	} else if v > u.highest+0x80000000 {
		v -= 1 << 32
	}
	if v > u.highest {
		u.highest = v
	}
	return v
}

type seqItem struct {
	ext int64
	pkt RTPPacket
}

// ReorderStream groups packets by SSRC, removes duplicates in the extended
// 16-bit sequence space, and returns the ordered stream. Wrap-around across
// 65535→0 is recognized. A consecutive run of missing sequence numbers becomes
// exactly one time interval once the wait window has passed; no packet is
// synthesized for it.
func ReorderStream(pkts []RTPPacket, opts ReorderOptions) ([]RTPPacket, []AnomalyError, RTPStats) {
	if opts.WaitWindow == 0 {
		opts.WaitWindow = 8
	}
	if opts.ClockRate == 0 {
		opts.ClockRate = 90000
	}
	bySSRC := map[uint32][]seqItem{}
	var stats RTPStats
	stats.Received = len(pkts)
	for _, p := range pkts {
		bySSRC[p.SSRC] = append(bySSRC[p.SSRC], seqItem{pkt: p})
	}
	ssrcs := make([]uint32, 0, len(bySSRC))
	for s := range bySSRC {
		ssrcs = append(ssrcs, s)
	}
	sort.Slice(ssrcs, func(i, j int) bool { return ssrcs[i] < ssrcs[j] })

	var out []RTPPacket
	var anomalies []AnomalyError
	for _, ssrc := range ssrcs {
		items := bySSRC[ssrc]
		var ext seqExtender
		for i := range items {
			items[i].ext = ext.extend(items[i].pkt.Seq)
		}
		// Deduplicate first, then judge reordering: a duplicate that arrives
		// late is not a reorder. Reorder is an arrival-order property, counted
		// when a new packet arrives behind the highest sequence so far.
		seen := map[int64]RTPPacket{}
		hi := int64(-1 << 62)
		for _, it := range items {
			if _, dup := seen[it.ext]; dup {
				stats.Duplicates++
				continue
			}
			if it.ext < hi {
				stats.Reordered++
			}
			if it.ext > hi {
				hi = it.ext
			}
			seen[it.ext] = it.pkt
		}
		keys := make([]int64, 0, len(seen))
		for k := range seen {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
		if len(keys) == 0 {
			continue
		}
		last := keys[len(keys)-1]

		// Map each sequence to a media-time offset in nanoseconds using the
		// RTP timestamp, unwrapped in sequence order (which is transmission
		// order, so it is monotonic apart from B-frames the caller may keep).
		var ts unwrap32
		baseTs := int64(0)
		nsOf := map[int64]int64{}
		for i, k := range keys {
			v := ts.extend(seen[k].Timestamp)
			if i == 0 {
				baseTs = v
			}
			nsOf[k] = (v - baseTs) * 1_000_000_000 / int64(opts.ClockRate)
		}

		for i, k := range keys {
			p := seen[k]
			out = append(out, p)
			if i == 0 {
				continue
			}
			prev := keys[i-1]
			if k == prev+1 {
				continue
			}
			holeStart, holeEnd := prev+1, k-1
			count := int(holeEnd - holeStart + 1)
			// Wait-window rule: a hole is reported only once WaitWindow
			// later sequence positions have been observed, so a late arrival
			// is not misreported as loss. A short trailing hole therefore
			// stays undecided rather than being guessed.
			if uint64(last-k) < opts.WaitWindow {
				continue
			}
			stats.Missing += count
			stats.Bursts++
			startNs, endNs := nsOf[prev], nsOf[k]
			if endNs < startNs {
				endNs = startNs
			}
			a := newAnomaly(CodeRTPMissingBurst, StageScan, "rtp", -1, fmt.Sprintf("ssrc=%d", ssrc))
			a.Interval = Interval{Start: startNs, End: endNs}
			a.Expected = fmt.Sprintf("seq=%d..%d", holeStart, holeEnd)
			a.Actual = fmt.Sprintf("absent (%d packets)", count)
			a.Message = fmt.Sprintf("ssrc %d lost %d consecutive packets", ssrc, count)
			a.Recoverable = false
			anomalies = append(anomalies, a)
		}
	}
	stats.Ordered = len(out)
	SortAnomalies(anomalies)
	return out, anomalies, stats
}

// RTPStreamRange returns the media-time span covered by ordered packets.
func RTPStreamRange(pkts []RTPPacket, clockRate uint32) Interval {
	if len(pkts) == 0 || clockRate == 0 {
		return Interval{}
	}
	var u unwrap32
	first := u.extend(pkts[0].Timestamp)
	last := first
	for _, p := range pkts[1:] {
		v := u.extend(p.Timestamp)
		if v > last {
			last = v
		}
	}
	start := int64(0)
	end := (last - first) * 1_000_000_000 / int64(clockRate)
	if end < start {
		end = start
	}
	return Interval{Start: start, End: end}
}

// seqExtender maps 16-bit RTP sequence numbers into a monotonic 64-bit space,
// recognizing wrap-around (65535→0) and rejecting a 32768 jump as a wrap.
type seqExtender struct {
	init    bool
	highest int64
}

func (e *seqExtender) extend(seq uint16) int64 {
	v := int64(seq)
	if !e.init {
		e.init = true
		e.highest = v
		return v
	}
	v |= e.highest &^ 0xFFFF
	if v < e.highest-0x8000 {
		v += 1 << 16
	} else if v > e.highest+0x8000 {
		v -= 1 << 16
	}
	if v > e.highest {
		e.highest = v
	}
	return v
}
