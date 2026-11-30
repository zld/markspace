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
// unwrapped 32-bit timestamp. Duplicates are marked rather than dropped so
// that statistics stay honest.
type Packet struct {
	Seq        uint16 `json:"seq"`
	ExtSeq     uint64 `json:"ext_seq"`
	Timestamp  uint32 `json:"timestamp"`
	ExtTS      uint64 `json:"ext_ts"`
	Marker     bool   `json:"marker"`
	PayloadLen int    `json:"payload_len"`
	// Duplicate marks a synthesised placeholder; real duplicates are counted
	// in LossReport and excluded from the reordered output.
	Duplicate bool `json:"duplicate"`
	// Reordered marks a packet that arrived after a higher sequence number.
	Reordered bool `json:"reordered,omitempty"`
	// Recovered marks a packet synthesised to fill a gap inside the window.
	Recovered bool `json:"recovered,omitempty"`
	// Unrecoverable marks a gap that exceeded the recovery window.
	Unrecoverable bool `json:"unrecoverable,omitempty"`
}

// LossReport summarises reordering, duplication and loss for one stream.
type LossReport struct {
	Received      int     `json:"received"`
	Unique        int     `json:"unique"`
	Duplicates    int     `json:"duplicates"`
	Reordered     int     `json:"reordered"`
	Lost          int     `json:"lost"`
	Recovered     int     `json:"recovered"`
	Unrecoverable int     `json:"unrecoverable"`
	RecoveryRate  float64 `json:"recovery_rate"`
}

// ErrNoPackets reports an empty RTP stream.
var ErrNoPackets = errors.New("media: no RTP packets")

// RecoverRTP parses raw RTP datagrams (each blob is one packet, optionally
// preceded by the 12-byte RTP header), reorders them by extended sequence
// number and fills in missing packets that fall inside the recovery window.
//
// The recovery window is the number of sequence numbers beyond the highest
// received one that a late packet may still fill; a gap whose missing run is
// longer than GapWindow is declared unrecoverable instead of being padded,
// because padding would fabricate media that never existed.
func RecoverRTP(raws [][]byte, gapWindow int) ([]Packet, LossReport, timeline.Issues, error) {
	var issues timeline.Issues
	if len(raws) == 0 {
		return nil, LossReport{}, issues, ErrNoPackets
	}
	if gapWindow <= 0 {
		gapWindow = 64
	}
	seqU := &timeline.Unwrapper{Bits: 16}
	tsU := &timeline.Unwrapper{Bits: 32}

	type seen struct {
		pkt Packet
		raw int
	}
	bySeq := map[uint64]seen{}
	var order []uint64
	var lastWideSeq uint64
	haveSeq := false
	dupCount := 0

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
			// Same sequence number: count once, keep the first copy, but a
			// conflicting timestamp is a transport defect worth reporting.
			dupCount++
			if prev.pkt.ExtTS != extTS {
				issues.Add(timeline.NewIssue(timeline.CodeRTPSequence, timeline.SeverityFatal,
					timeline.SourceLoc{Path: "rtp", Offset: int64(i)},
					"duplicate sequence %d carries timestamp %d, first copy had %d",
					p.SequenceNumber, extTS, prev.pkt.ExtTS))
			}
			continue
		}
		pkt := Packet{
			Seq: p.SequenceNumber, ExtSeq: ext,
			Timestamp: p.Timestamp, ExtTS: extTS,
			Marker: p.Marker, PayloadLen: len(p.Payload),
		}
		bySeq[ext] = seen{pkt: pkt, raw: i}
		order = append(order, ext)
		if haveSeq && ext < lastWideSeq {
			pkt.Reordered = true
			s := bySeq[ext]
			s.pkt.Reordered = true
			bySeq[ext] = s
		}
		if !haveSeq || ext > lastWideSeq {
			lastWideSeq = ext
			haveSeq = true
		}
	}

	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	rep := LossReport{Received: len(raws), Unique: len(order), Duplicates: dupCount}
	out := make([]Packet, 0, len(order))
	for i, seq := range order {
		pkt := bySeq[seq].pkt
		if pkt.Reordered {
			rep.Reordered++
		}
		if i > 0 {
			prev := out[len(out)-1]
			if gap := seq - prev.ExtSeq - 1; gap > 0 {
				if gap > uint64(gapWindow) {
					rep.Unrecoverable += int(gap)
					rep.Lost += int(gap)
					issues.Add(timeline.NewIssue(timeline.CodeRTPLossWindow, timeline.SeverityWarning,
						timeline.SourceLoc{Path: "rtp", Offset: int64(seq)},
						"gap of %d packets after sequence %d exceeds recovery window %d", gap, prev.ExtSeq, gapWindow))
				} else {
					for m := prev.ExtSeq + 1; m < seq; m++ {
						out = append(out, Packet{
							ExtSeq: m, Recovered: true,
							Timestamp: prev.Timestamp, ExtTS: prev.ExtTS,
						})
						rep.Recovered++
						rep.Lost++
					}
				}
			}
		}
		out = append(out, pkt)
	}
	if rep.Lost > 0 {
		rep.RecoveryRate = float64(rep.Recovered) / float64(rep.Lost)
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
