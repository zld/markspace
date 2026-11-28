// Package rtp validates RTP packet streams and maps their 32-bit timestamps
// onto the shared nanosecond clock. It uses pion/rtp for wire decoding so the
// parsing rules match the reference implementation.
package rtp

import (
	"fmt"
	"sort"

	"github.com/pion/rtp"

	"archivectl/internal/clock"
)

// Issue is one timeline anomaly.
type Issue struct {
	Code   string `json:"code"`
	Packet int    `json:"packet"` // 1-based arrival index
	Seq    uint16 `json:"seq"`
	Detail string `json:"detail"`
}

func (i Issue) String() string {
	return fmt.Sprintf("%s packet=%d seq=%d: %s", i.Code, i.Packet, i.Seq, i.Detail)
}

// Packet is a decoded RTP packet with its arrival index.
type Packet struct {
	Arrival    int
	Seq        uint16
	Timestamp  uint32
	Marker     bool
	PayloadLen int
	SSRC       uint32
}

// Options configures timeline validation.
type Options struct {
	ClockRate uint32 // RTP timestamp ticks per second; required
	MaxGap    int    // largest tolerated sequence gap before E_RTP_SEQUENCE; 0 means report all
}

// Timeline is the validated view of one RTP stream.
type Timeline struct {
	SSRC        uint32   `json:"ssrc"`
	ClockRate   uint32   `json:"clock_rate"`
	Packets     []Packet `json:"packets"`
	Extended    []int64  `json:"extended_seq"` // unwrapped sequence numbers
	StartTs     uint32   `json:"start_timestamp"`
	EndTs       uint32   `json:"end_timestamp"`
	StartNs     int64    `json:"start_ns"`
	EndNs       int64    `json:"end_ns"`
	DurationNs  int64    `json:"duration_ns"`
	PacketCount int      `json:"packet_count"`
	PayloadByte int64    `json:"payload_bytes"`
	Lost        int      `json:"lost"`
	Duplicates  int      `json:"duplicates"`
	Reordered   int      `json:"reordered"`
	Issues      []Issue  `json:"issues,omitempty"`
	Clean       bool     `json:"clean"`
}

// Parse decodes raw RTP packet blobs and validates the stream.
func Parse(blobs [][]byte, opts Options) (*Timeline, error) {
	if opts.ClockRate == 0 {
		return nil, clock.New(clock.CodeRTPTimestamp, clock.ErrRTPTimestamp, "clock rate required")
	}
	tl := &Timeline{ClockRate: opts.ClockRate, Clean: true}
	for i, blob := range blobs {
		var pkt rtp.Packet
		if err := pkt.Unmarshal(blob); err != nil {
			tl.addIssue(clock.CodeRTPTimestamp, i+1, 0, "undecodable RTP packet: "+err.Error())
			continue
		}
		tl.SSRC = pkt.SSRC
		tl.Packets = append(tl.Packets, Packet{
			Arrival:    i + 1,
			Seq:        pkt.SequenceNumber,
			Timestamp:  pkt.Timestamp,
			Marker:     pkt.Marker,
			PayloadLen: len(pkt.Payload),
			SSRC:       pkt.SSRC,
		})
	}
	if len(tl.Packets) == 0 {
		tl.Clean = false
		return tl, nil
	}
	tl.ssrcCheck()
	tl.unwrapSequences()
	tl.checkSequenceGaps(opts.MaxGap)
	tl.mapTimestamps()
	return tl, nil
}

func (tl *Timeline) addIssue(code string, arrival int, seq uint16, detail string) {
	tl.Issues = append(tl.Issues, Issue{Code: code, Packet: arrival, Seq: seq, Detail: detail})
	tl.Clean = false
}

func (tl *Timeline) ssrcCheck() {
	first := tl.Packets[0].SSRC
	for _, p := range tl.Packets[1:] {
		if p.SSRC != first {
			tl.addIssue(clock.CodeRTPSec, p.Arrival, p.Seq, fmt.Sprintf("SSRC changed from %d to %d", first, p.SSRC))
		}
	}
}

// unwrapSequences converts 16-bit sequence numbers to a monotonic 64-bit
// space, preserving arrival order and tolerating wraps. Each new value is
// placed in the 65536-window nearest the previous value, which also keeps
// reordered packets adjacent instead of misreading them as huge jumps.
func (tl *Timeline) unwrapSequences() {
	tl.Extended = make([]int64, len(tl.Packets))
	if len(tl.Packets) == 0 {
		return
	}
	last := int64(tl.Packets[0].Seq)
	tl.Extended[0] = last
	for i := 1; i < len(tl.Packets); i++ {
		seq := int64(tl.Packets[i].Seq)
		// Choose the cyclic offset k minimizing |seq + 65536k - last|.
		base := last &^ 0xFFFF
		candidates := []int64{base + seq, base - 65536 + seq, base + 65536 + seq}
		best := candidates[0]
		bestDist := abs64(best - last)
		for _, cand := range candidates[1:] {
			if d := abs64(cand - last); d < bestDist {
				best = cand
				bestDist = d
			}
		}
		tl.Extended[i] = best
		last = best
	}
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// checkSequenceGaps classifies losses, duplicates and reordering.
func (tl *Timeline) checkSequenceGaps(maxGap int) {
	seen := map[int64]bool{}
	var expected int64
	for i, ext := range tl.Extended {
		pkt := tl.Packets[i]
		if seen[ext] {
			tl.Duplicates++
			tl.addIssue(clock.CodeRTPSec, pkt.Arrival, pkt.Seq, "duplicate sequence number")
			continue
		}
		seen[ext] = true
		if i == 0 {
			expected = ext + 1
			continue
		}
		switch {
		case ext < expected:
			tl.Reordered++
			tl.addIssue(clock.CodeRTPSec, pkt.Arrival, pkt.Seq,
				fmt.Sprintf("out-of-order sequence: got %d expected %d", ext, expected))
		case ext > expected:
			gap := int(ext - expected)
			if maxGap == 0 || gap <= maxGap {
				tl.Lost += gap
				tl.addIssue(clock.CodeRTPSec, pkt.Arrival, pkt.Seq,
					fmt.Sprintf("sequence gap of %d packets before %d", gap, ext))
			}
			expected = ext + 1
		default:
			expected = ext + 1
		}
	}
}

// mapTimestamps converts RTP timestamps to nanoseconds, handling 32-bit wrap
// and reporting non-monotonic timestamps.
func (tl *Timeline) mapTimestamps() {
	first := tl.Packets[0]
	tl.StartTs = first.Timestamp
	tl.PacketCount = len(tl.Packets)
	var prevExt uint64
	var maxExt uint64
	var minExt uint64
	minSet := false
	extended := make([]uint64, len(tl.Packets))
	for i, p := range tl.Packets {
		var ext uint64
		if i == 0 {
			ext = uint64(p.Timestamp)
		} else {
			diff := int64(int32(p.Timestamp - uint32(prevExt)))
			ext = uint64(int64(prevExt) + diff)
		}
		extended[i] = ext
		if !minSet || ext < minExt {
			minExt = ext
			minSet = true
		}
		if ext > maxExt {
			maxExt = ext
		}
		prevExt = ext
		tl.PayloadByte += int64(p.PayloadLen)
	}
	tl.StartTs = uint32(extended[0])
	tl.EndTs = uint32(extended[len(extended)-1])
	startNs, err := ticksToNs(extended[0], tl.ClockRate)
	if err == nil {
		tl.StartNs = startNs
	}
	last := extended[len(extended)-1]
	// Prefer the max timestamp for the end to avoid a trailing reordered
	// packet shortening the stream.
	if last < maxExt {
		last = maxExt
	}
	endNs, err := ticksToNs(last, tl.ClockRate)
	if err == nil {
		tl.EndNs = endNs
	}
	tl.DurationNs = tl.EndNs - tl.StartNs
	for i := 1; i < len(extended); i++ {
		if extended[i] < extended[i-1] {
			pkt := tl.Packets[i]
			tl.addIssue(clock.CodeRTPTimestamp, pkt.Arrival, pkt.Seq,
				fmt.Sprintf("timestamp regressed: %d < %d", pkt.Timestamp, tl.Packets[i-1].Timestamp))
		}
	}
}

// ticksToNs converts RTP clock ticks to nanoseconds using exact integer math
// with whole-second splitting to avoid overflow.
func ticksToNs(ticks uint64, rate uint32) (int64, error) {
	if rate == 0 {
		return 0, clock.New(clock.CodeRTPTimestamp, clock.ErrRTPTimestamp, "zero clock rate")
	}
	sec := ticks / uint64(rate)
	rem := ticks % uint64(rate)
	if sec > uint64(clock.Second)*300 {
		return 0, clock.New(clock.CodeOverflow, clock.ErrOverflow, "rtp timestamp too large")
	}
	return int64(sec)*clock.Second + int64(rem)*clock.Second/int64(rate), nil
}

// ToNanos converts an arbitrary RTP timestamp (not necessarily observed) to
// nanoseconds relative to the first packet.
func (tl *Timeline) ToNanos(ts uint32) int64 {
	if len(tl.Packets) == 0 || tl.ClockRate == 0 {
		return 0
	}
	diff := int64(int32(ts - tl.StartTs))
	ticks := int64(tl.StartTs) + diff
	if ticks < 0 {
		ticks = 0
	}
	ns, err := ticksToNs(uint64(ticks), tl.ClockRate)
	if err != nil {
		return 0
	}
	return ns - tl.StartNs
}

// RelativeNanos maps a timestamp onto zero-based stream time.
func (tl *Timeline) RelativeNanos(ts uint32) int64 { return tl.ToNanos(ts) }

// SortedIssues returns issues ordered by arrival index.
func (tl *Timeline) SortedIssues() []Issue {
	out := append([]Issue(nil), tl.Issues...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Packet < out[j].Packet })
	return out
}

// Summary returns stable one-line descriptions.
func (tl *Timeline) Summary() []string {
	out := make([]string, 0, len(tl.Issues))
	for _, is := range tl.Issues {
		out = append(out, is.String())
	}
	return out
}
