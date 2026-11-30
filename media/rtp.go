package media

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sort"

	"github.com/pion/rtp"

	"mediad/timeline"
)

// Packet is one received RTP packet with its extended sequence number and the
// unwrapped 32-bit timestamp. Duplicates are counted but not repeated.
type Packet struct {
	Seq        uint16 `json:"seq"`
	ExtSeq     uint64 `json:"ext_seq"`
	Timestamp  uint32 `json:"timestamp"`
	ExtTS      uint64 `json:"ext_ts"`
	Marker     bool   `json:"marker"`
	PayloadLen int    `json:"payload_len"`
	// Reordered marks a packet that arrived after a higher sequence number was
	// already seen. It is still real media: it was recovered from jitter or a
	// retransmission inside the reorder window.
	Reordered bool `json:"reordered,omitempty"`
}

// Gap is a run of sequence numbers that never arrived.
type Gap struct {
	// After is the last sequence number received before the hole.
	After uint64 `json:"after"`
	// Count is how many positions are missing.
	Count int `json:"count"`
	// Unrecoverable is set when the run is longer than the recovery window:
	// no retransmission could still arrive in time for it.
	Unrecoverable bool `json:"unrecoverable"`
}

// LossReport summarises reordering, duplication, loss and recovery for one
// stream.
//
//	Unique        distinct sequence numbers that arrived
//	Reordered     arrivals that filled a hole below the high-water mark
//	Recovered     holes a real arrival filled inside the window
//	Unrecoverable late arrivals beyond the window (bytes present, unusable live)
//	Lost          positions inside [first,last] whose bytes never arrived
//	RecoveryRate  Recovered / (Recovered + Unrecoverable + Lost)
//
// No packet is synthesised: a hole whose bytes never arrive stays a hole and
// is reported with its position.
type LossReport struct {
	Received      int     `json:"received"`
	Unique        int     `json:"unique"`
	Duplicates    int     `json:"duplicates"`
	Reordered     int     `json:"reordered"`
	Recovered     int     `json:"recovered"`
	Lost          int     `json:"lost"`
	Unrecoverable int     `json:"unrecoverable"`
	RecoveryRate  float64 `json:"recovery_rate"`
	FirstSeq      uint64  `json:"first_seq"`
	LastSeq       uint64  `json:"last_seq"`
	Gaps          []Gap   `json:"gaps,omitempty"`
}

// ErrNoPackets reports an empty RTP stream.
var ErrNoPackets = errors.New("media: no RTP packets")

// RecoverRTP parses raw RTP datagrams, unwraps sequence numbers, removes exact
// duplicates and accounts for holes in arrival order.
//
// A position counts as recovered when a real packet for it arrives after a
// higher sequence number, i.e. it filled a hole that the jitter window was
// still holding open. A position that never arrives is lost; a lost run
// longer than the window is additionally flagged unrecoverable.
func RecoverRTP(raws [][]byte, window int) ([]Packet, LossReport, timeline.Issues, error) {
	var issues timeline.Issues
	if len(raws) == 0 {
		return nil, LossReport{}, issues, ErrNoPackets
	}
	if window <= 0 {
		window = 64
	}
	seqU := &timeline.Unwrapper{Bits: 16}
	tsU := &timeline.Unwrapper{Bits: 32}

	rep := LossReport{Received: len(raws)}
	bySeq := map[uint64]Packet{}
	var arrivals []uint64
	var hi, lo uint64
	haveHi := false

	for i, raw := range raws {
		var p rtp.Packet
		if err := p.Unmarshal(raw); err != nil {
			issues.Add(timeline.NewIssue(timeline.CodeRTPSequence, timeline.SeverityFatal,
				timeline.SourceLoc{Path: "rtp", Offset: int64(i)},
				"packet %d does not parse: %v", i, err))
			continue
		}
		ext, _, err := seqU.ExtendWide(uint64(p.SequenceNumber))
		if err != nil {
			issues.Add(timeline.NewIssue(timeline.CodeRTPSequence, timeline.SeverityFatal,
				timeline.SourceLoc{Path: "rtp", Offset: int64(i)},
				"packet %d sequence %d is ambiguous: %v", i, p.SequenceNumber, err))
			continue
		}
		extTS, _, err := tsU.Extend(p.Timestamp)
		if err != nil {
			issues.Add(timeline.NewIssue(timeline.CodeBadTimestamp, timeline.SeverityFatal,
				timeline.SourceLoc{Path: "rtp", Offset: int64(i), Track: timeline.TrackRTP},
				"packet %d timestamp %d is ambiguous: %v", i, p.Timestamp, err))
			continue
		}
		if prev, dup := bySeq[ext]; dup {
			rep.Duplicates++
			if prev.ExtTS != extTS {
				issues.Add(timeline.NewIssue(timeline.CodeRTPSequence, timeline.SeverityFatal,
					timeline.SourceLoc{Path: "rtp", Offset: int64(i)},
					"duplicate sequence %d carries timestamp %d, first copy had %d",
					p.SequenceNumber, extTS, prev.ExtTS))
			}
			continue
		}
		pkt := Packet{
			Seq: p.SequenceNumber, ExtSeq: ext, Timestamp: p.Timestamp, ExtTS: extTS,
			Marker: p.Marker, PayloadLen: len(p.Payload),
		}
		if haveHi {
			if ext < hi {
				// This arrival fills a hole below the high-water mark. Offline
				// processing can always place it, so the bytes are recovered;
				// if it landed beyond the window it is also flagged late
				// because a live playout could not have waited for it.
				pkt.Reordered = true
				rep.Reordered++
				if hi-ext <= uint64(window) {
					rep.Recovered++
				} else {
					rep.Unrecoverable++
					issues.Add(timeline.NewIssue(timeline.CodeRTPLossWindow, timeline.SeverityWarning,
						timeline.SourceLoc{Path: "rtp", Offset: int64(i)},
						"packet %d (seq %d) arrived %d positions late, beyond window %d",
						i, ext, hi-ext, window))
				}
			} else {
				hi = ext
			}
		} else {
			hi = ext
			lo = ext
			haveHi = true
		}
		if ext < lo {
			lo = ext
		}
		bySeq[ext] = pkt
		arrivals = append(arrivals, ext)
	}
	if len(arrivals) == 0 {
		return nil, rep, issues, ErrNoPackets
	}
	rep.Unique = len(bySeq)
	rep.LastSeq = hi
	// The scanned range must span the smallest observed sequence, not just
	// the first arrival: a late packet below the first arrival would otherwise
	// hide every hole between it and that arrival.
	rep.FirstSeq = lo

	// Holes that were never filled are lost. A run longer than the window is
	// additionally unrecoverable.
	var cur *Gap
	for seq := rep.FirstSeq; seq <= rep.LastSeq; seq++ {
		if _, ok := bySeq[seq]; ok {
			if cur != nil {
				rep.Gaps = append(rep.Gaps, *cur)
				cur = nil
			}
			continue
		}
		if cur == nil {
			cur = &Gap{After: seq - 1}
		}
		cur.Count++
	}
	if cur != nil {
		rep.Gaps = append(rep.Gaps, *cur)
	}
	for i := range rep.Gaps {
		g := &rep.Gaps[i]
		if g.Count > window {
			g.Unrecoverable = true
		}
		rep.Lost += g.Count
		issues.Add(timeline.NewIssue(timeline.CodeRTPLossWindow, timeline.SeverityWarning,
			timeline.SourceLoc{Path: "rtp", Offset: int64(g.After)},
			"gap of %d packet(s) after sequence %d never arrived (window %d)",
			g.Count, g.After, window))
	}

	out := make([]Packet, 0, len(bySeq))
	for _, seq := range arrivals {
		out = append(out, bySeq[seq])
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ExtSeq < out[j].ExtSeq })

	// Every position that needed repair is either recovered inside the
	// window, unusable because it arrived too late, or never arrived. All
	// three belong in the denominator; otherwise a stream that only receives
	// late packets would report a rate above 1.
	denom := rep.Recovered + rep.Unrecoverable + rep.Lost
	if denom > 0 {
		rep.RecoveryRate = float64(rep.Recovered) / float64(denom)
	} else {
		rep.RecoveryRate = 1
	}
	return out, rep, issues, nil
}

// RTPPayloadTime converts a packet's unwrapped RTP timestamp to an absolute
// time tick in the given timebase, given the clock start in 90 kHz ticks.
func RTPPayloadTime(extTS uint64, clockStart uint64, tb timeline.Timebase) (timeline.Tick, error) {
	if err := tb.Valid(); err != nil {
		return timeline.Tick{}, err
	}
	if extTS < clockStart {
		return timeline.Tick{}, fmt.Errorf("media: rtp timestamp %d precedes clock start %d", extTS, clockStart)
	}
	src := timeline.Tick{Value: extTS - clockStart, TB: timeline.Timebase{Ticks: 90000}}
	return src.Convert(tb)
}

// ParseRTPFile splits a datagram capture file into individual packets. Each
// packet is framed as a 4-byte big-endian length followed by the RTP bytes so
// that captures are self-delimiting and corruption is detectable.
func ParseRTPFile(data []byte) ([][]byte, error) {
	var out [][]byte
	pos := 0
	for pos < len(data) {
		if pos+4 > len(data) {
			return nil, fmt.Errorf("media: rtp capture truncated at %d (need 4-byte length)", pos)
		}
		n := int(binary.BigEndian.Uint32(data[pos:]))
		pos += 4
		if n < 12 || pos+n > len(data) {
			return nil, fmt.Errorf("media: rtp capture at %d declares %d bytes, %d available", pos-4, n, len(data)-pos)
		}
		out = append(out, data[pos:pos+n])
		pos += n
	}
	return out, nil
}
