// Package timeline turns synthetic RTP track streams into a normalized
// multi-track timeline: every timestamp is an exact rational nanosecond
// value on a shared origin, clip intervals are half-open [start,end) and
// transitions retain their source track. Validation failures carry the
// offending track and packet index.
package timeline

import (
	"bytes"
	"encoding/binary"

	"github.com/pion/rtp"

	"relayctl/internal/clock"
	"relayctl/internal/fault"
	"relayctl/internal/samplemedia"
)

// Clip is one half-open edit interval [StartNanos, EndNanos).
type Clip struct {
	Index       int
	StartTick   uint32
	EndTick     uint32 // exclusive
	StartNanos  clock.Fraction
	EndNanos    clock.Fraction
	PacketCount int
}

// DurationNanos returns the exact clip length in nanoseconds.
func (c Clip) DurationNanos() clock.Fraction {
	d, err := c.EndNanos.Sub(c.StartNanos)
	if err != nil {
		return clock.Fraction{}
	}
	return d
}

// Transition links two tracks over a half-open interval.
type Transition struct {
	SourceTrack   uint16
	DestTrack     uint16
	StartTick     uint64
	DurationTick  uint32
	StartNanos    clock.Fraction
	DurationNanos clock.Fraction
	PacketIndex   int
}

// Track is the normalized view of one RTP stream.
type Track struct {
	ID    uint16
	SSRC  uint32
	Rate  clock.Rate
	Clips []Clip
}

// Timeline is the complete normalized multi-track edit.
type Timeline struct {
	Tracks      []Track
	Transitions []Transition
}

// ClipGuide optionally bounds a track's valid tick window. It lets callers
// reject clips that run past the declared track duration.
type ClipGuide struct {
	TrackID    uint16
	MaxEndTick uint64 // exclusive upper bound on clip end ticks
}

// Parse consumes the RTP streams and returns the normalized timeline.
func Parse(streams []*samplemedia.TrackStream, guides []ClipGuide) (*Timeline, error) {
	tl := &Timeline{}
	guideByTrack := map[uint16]ClipGuide{}
	for _, g := range guides {
		guideByTrack[g.TrackID] = g
	}
	for _, st := range streams {
		rate := clock.Rate{Num: uint64(st.Rate), Den: 1}
		if !rate.Valid() {
			return nil, fault.New(fault.CodeInvalidTimebase,
				"track %d declares invalid rate %d", st.TrackID, st.Rate).
				At(fault.Location{Component: "timeline", Track: int(st.TrackID)})
		}
		tr := Track{ID: st.TrackID, SSRC: st.SSRC, Rate: rate}
		groups, err := groupClips(st)
		if err != nil {
			return nil, err
		}
		for idx, g := range groups {
			clip, err := buildClip(st.TrackID, rate, idx, st.Packets[g.first:g.last+1], g)
			if err != nil {
				return nil, err
			}
			if g2, ok := guideByTrack[st.TrackID]; ok &&
				uint64(clip.EndTick) > g2.MaxEndTick {
				return nil, fault.New(fault.CodeClipOutOfRange,
					"clip %d ends at tick %d, track bound is %d",
					idx, clip.EndTick, g2.MaxEndTick).
					At(fault.Location{Component: "timeline",
						Track: int(st.TrackID), Packet: g.last})
			}
			tr.Clips = append(tr.Clips, clip)
		}
		tl.Tracks = append(tl.Tracks, tr)

		for i, p := range st.Packets {
			if p.PayloadType != samplemedia.PTTransition {
				continue
			}
			tr2, err := buildTransition(st.TrackID, rate, p, i)
			if err != nil {
				return nil, err
			}
			tl.Transitions = append(tl.Transitions, tr2)
		}
	}
	tl.alignClipEnds()
	return tl, nil
}

// packetGroup is the inclusive packet-index span of one clip.
type packetGroup struct {
	first, last int
}

// groupClips splits a stream at marker bits, which close each clip.
func groupClips(st *samplemedia.TrackStream) ([]packetGroup, error) {
	var groups []packetGroup
	start := -1
	count := 0
	for i, p := range st.Packets {
		if p.PayloadType == samplemedia.PTTransition {
			continue
		}
		if p.SSRC != st.SSRC {
			return nil, fault.New(fault.CodeMalformedRTP,
				"foreign SSRC in track %d stream", st.TrackID).
				At(fault.Location{Component: "timeline", Track: int(st.TrackID), Packet: i})
		}
		if start < 0 {
			start = i
		}
		count++
		if p.Marker {
			groups = append(groups, packetGroup{first: start, last: i})
			start = -1
		}
	}
	if count == 0 {
		return nil, fault.New(fault.CodeMalformedRTP, "track %d has no media packets", st.TrackID).
			At(fault.Location{Component: "timeline", Track: int(st.TrackID)})
	}
	if start >= 0 {
		return nil, fault.New(fault.CodeMalformedRTP,
			"unterminated clip in track %d", st.TrackID).
			At(fault.Location{Component: "timeline", Track: int(st.TrackID), Packet: start})
	}
	return groups, nil
}

// buildClip normalizes one clip group. All packets in a group share one RTP
// timestamp in the fixtures; the half-open end tick is derived from the next
// clip's start, falling back to one tick past the final packet.
func buildClip(tid uint16, rate clock.Rate, idx int, pkts []*rtp.Packet, g packetGroup) (Clip, error) {
	startTick := pkts[0].Timestamp
	for _, p := range pkts {
		if p.Timestamp != startTick {
			return Clip{}, fault.New(fault.CodeMalformedRTP,
				"clip %d mixes timestamps %d and %d", idx, startTick, p.Timestamp).
				At(fault.Location{Component: "timeline", Track: int(tid), Packet: g.first})
		}
	}
	endTick := pkts[len(pkts)-1].Timestamp + 1
	if endTick <= startTick { // uint32 wraparound or zero span
		return Clip{}, fault.New(fault.CodeNegativeDuration,
			"clip %d has non-positive tick span starting %d", idx, startTick).
			At(fault.Location{Component: "timeline", Track: int(tid), Packet: g.last})
	}
	startN, err := clock.TicksToNanos(int64(startTick), rate)
	if err != nil {
		return Clip{}, fault.As(err).At(fault.Location{
			Component: "timeline", Track: int(tid), Packet: g.first})
	}
	endN, err := clock.TicksToNanos(int64(endTick), rate)
	if err != nil {
		return Clip{}, fault.As(err).At(fault.Location{
			Component: "timeline", Track: int(tid), Packet: g.last})
	}
	if endN.Cmp(startN) <= 0 {
		return Clip{}, fault.New(fault.CodeNegativeDuration,
			"clip %d end %s does not follow start %s", idx, endN, startN).
			At(fault.Location{Component: "timeline", Track: int(tid), Packet: g.last})
	}
	return Clip{
		Index: idx, StartTick: startTick, EndTick: endTick,
		StartNanos: startN, EndNanos: endN,
		PacketCount: len(pkts),
	}, nil
}

// alignClipEnds makes each non-final clip half-open against the following
// clip's start tick and recomputes the nanosecond endpoint to stay exact.
func (tl *Timeline) alignClipEnds() {
	for ti := range tl.Tracks {
		tr := &tl.Tracks[ti]
		clips := tr.Clips
		for i := 0; i+1 < len(clips); i++ {
			clips[i].EndTick = clips[i+1].StartTick
			endN, err := clock.TicksToNanos(int64(clips[i].EndTick), tr.Rate)
			if err == nil {
				clips[i].EndNanos = endN
			}
		}
	}
}

func buildTransition(destTid uint16, rate clock.Rate, p *rtp.Packet, idx int) (Transition, error) {
	pl := p.Payload
	if len(pl) < 16 || !bytes.Equal(pl[0:4], samplemedia.TransitionMagic[:]) {
		return Transition{}, fault.New(fault.CodeMalformedRTP,
			"transition packet %d missing magic header", idx).
			At(fault.Location{Component: "timeline", Track: int(destTid), Packet: idx})
	}
	src := binary.BigEndian.Uint16(pl[4:6])
	dst := binary.BigEndian.Uint16(pl[6:8])
	start := uint64(binary.BigEndian.Uint32(pl[8:12]))
	dur := binary.BigEndian.Uint32(pl[12:16])
	if dst != destTid {
		return Transition{}, fault.New(fault.CodeMalformedRTP,
			"transition destination %d does not match stream track %d", dst, destTid).
			At(fault.Location{Component: "timeline", Track: int(destTid), Packet: idx})
	}
	if dur == 0 {
		return Transition{}, fault.New(fault.CodeNegativeDuration,
			"transition has zero duration").
			At(fault.Location{Component: "timeline", Track: int(destTid), Packet: idx})
	}
	startN, err := clock.TicksToNanos(int64(start), rate)
	if err != nil {
		return Transition{}, fault.As(err).At(fault.Location{
			Component: "timeline", Track: int(destTid), Packet: idx})
	}
	durN, err := clock.TicksToNanos(int64(dur), rate)
	if err != nil {
		return Transition{}, fault.As(err).At(fault.Location{
			Component: "timeline", Track: int(destTid), Packet: idx})
	}
	return Transition{
		SourceTrack: src, DestTrack: dst, StartTick: start, DurationTick: dur,
		StartNanos: startN, DurationNanos: durN, PacketIndex: idx,
	}, nil
}
