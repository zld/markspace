package demo

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"sort"

	"mediasync/internal/audio"
	"mediasync/internal/bitstream"
	"mediasync/internal/fault"
	"mediasync/internal/fixture"
	"mediasync/internal/index"
	"mediasync/internal/mp4probe"
	"mediasync/internal/subtitle"
	"mediasync/internal/timeline"
)

func sha256sum(b []byte) [32]byte { return sha256.Sum256(b) }

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

// buildGraph constructs the explicit track graph: video is the base, RTP
// dialogue depends on video, subtitles depend on dialogue, and effects depend
// on the event timeline.
func buildGraph(m fixture.Manifest) *timeline.Graph {
	g, err := timeline.NewGraph(timeline.MustRational(int64(m.VideoTimescale), 1))
	if err != nil {
		panic(err)
	}
	add := func(t timeline.Track) {
		if err := g.Add(t); err != nil {
			panic(err)
		}
	}
	frameDur := int64(m.VideoTimescale) / int64(m.FPS)
	add(timeline.Track{ID: fixture.TrackVideo, Kind: timeline.KindVideo, Name: "video",
		Timescale: timeline.MustRational(int64(m.VideoTimescale), 1), DurationTicks: int64(m.Frames) * frameDur})
	add(timeline.Track{ID: fixture.TrackAudio, Kind: timeline.KindAudio, Name: "dialogue",
		Timescale: timeline.MustRational(int64(m.AudioTimescale), 1), DurationTicks: int64(m.Seconds) * int64(m.AudioTimescale),
		Deps: []uint32{fixture.TrackVideo}})
	add(timeline.Track{ID: fixture.TrackDialogue, Kind: timeline.KindDialogue, Name: "event-lines",
		Timescale: timeline.MustRational(fixture.EventTrackTimescale, 1), DurationTicks: int64(m.Seconds) * fixture.EventTrackTimescale,
		Deps: []uint32{fixture.TrackAudio}})
	add(timeline.Track{ID: fixture.TrackSubtitle, Kind: timeline.KindSubtitle, Name: "subs",
		Timescale: timeline.MustRational(fixture.SubtitleTicksPerSecond, 1), DurationTicks: int64(m.Seconds) * fixture.SubtitleTicksPerSecond,
		Deps: []uint32{fixture.TrackDialogue}})
	add(timeline.Track{ID: fixture.TrackSFX, Kind: timeline.KindSFX, Name: "sfx",
		Timescale: timeline.MustRational(fixture.PCMTimescale, 1), DurationTicks: int64(m.Seconds) * fixture.PCMTimescale,
		Deps: []uint32{fixture.TrackAudio}})
	return g
}

// checkDialogue validates RTP packet headers with pion/rtp and tracks the
// dialogue media clock. Packets are fixed size (the manifest records the
// payload size), so boundaries are recovered without a length prefix.
func checkDialogue(data []byte, m fixture.Manifest, sum *Summary) fault.Report {
	rep := fault.Report{Stage: "dialogue"}
	if m.RTPPayloadSize <= 0 {
		rep.Add(fault.Fault{Kind: fault.KindIncompleteHeader, Detail: "manifest declares no RTP payload size"})
		return rep
	}
	// The generator emits packets with no CSRC list and no extension, so a
	// packet is a 12-byte fixed header plus the declared payload.
	const rtpHeaderLen = 12
	pktLen := rtpHeaderLen + m.RTPPayloadSize
	var stamps []uint32
	for off := 0; off < len(data); off += pktLen {
		end := off + pktLen
		if end > len(data) {
			rep.Add(fault.Fault{Kind: fault.KindTruncatedSegment,
				Bytes:  &fault.ByteRange{Start: int64(off), End: int64(len(data))},
				Detail: fmt.Sprintf("RTP packet truncated: %d of %d bytes present", len(data)-off, pktLen)})
			break
		}
		p, f := bitstream.ParseRTP(data[off:end])
		if f != nil {
			f.Bytes = &fault.ByteRange{Start: int64(off), End: int64(end)}
			rep.Add(*f)
			continue
		}
		if p.Version != 2 {
			rep.Add(fault.Fault{Kind: fault.KindIncompleteHeader,
				Bytes:  &fault.ByteRange{Start: int64(off), End: int64(end)},
				Detail: fmt.Sprintf("RTP version %d is not 2", p.Version)})
		}
		if len(p.Payload) != m.RTPPayloadSize {
			rep.Add(fault.Fault{Kind: fault.KindIllegalLength,
				Bytes:  &fault.ByteRange{Start: int64(off), End: int64(end)},
				Detail: fmt.Sprintf("payload %d bytes, expected %d", len(p.Payload), m.RTPPayloadSize)})
		}
		stamps = append(stamps, bitstream.RTPTimestampU32(p))
	}
	sum.DialogueFrames = len(stamps)
	if len(stamps) == 0 {
		return rep
	}
	step := uint32(fixture.AudioTicksPerSecond / m.FPS)
	jitter, jrep := timeline.CheckRTP(stamps, step, fixture.TrackAudio)
	sum.RTPMaxGap = jitter.MaxGap
	rep.Faults = append(rep.Faults, jrep.Faults...)
	if jitter.MaxGap > int64(step) {
		rep.Add(fault.Fault{Kind: fault.KindAlignment, TrackID: fixture.TrackAudio, HasTrack: true,
			Ticks:  &fault.TickRange{Start: 0, End: int64(len(stamps)) * int64(step), Base: "90000/1"},
			Detail: fmt.Sprintf("RTP media clock gap %d exceeds nominal step %d", jitter.MaxGap, step)})
	}
	return rep
}

// checkAlignment maps each dialogue line, subtitle cue and effect onto the
// event timeline and returns the worst absolute error in event ticks.
func checkAlignment(g *timeline.Graph, m fixture.Manifest, doc subtitle.Document, pcm audio.Stats, f audio.Format, tol int64) (fault.Report, int64) {
	rep := fault.Report{Stage: "timeline"}
	var maxErr int64

	anchorByName := map[string]fixture.DialogueCue{}
	for _, d := range m.Dialogue {
		anchorByName[d.Anchor] = d
	}
	cuesByAnchor := map[string]subtitle.Cue{}
	for _, c := range doc.Cues {
		if c.Anchor != "" {
			cuesByAnchor[c.Anchor] = c
		}
	}
	for _, d := range m.Dialogue {
		// Dialogue line on its own track -> event ticks.
		lineEv, _, err := timeline.MustRational(int64(fixture.AudioTicksPerSecond), 1).ScaleTicks(d.Start, timeline.MustRational(fixture.EventTrackTimescale, 1))
		if err != nil {
			rep.Add(fault.Fault{Kind: fault.KindOverflow, TrackID: fixture.TrackDialogue, HasTrack: true, Detail: err.Error()})
			continue
		}
		if diff := abs64(lineEv - d.EventStart); diff > maxErr {
			maxErr = diff
		}
		// Subtitle cue start in ms -> event ticks is 1:1.
		cue, ok := cuesByAnchor[d.Anchor]
		if !ok {
			rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: fixture.TrackSubtitle, HasTrack: true,
				Ticks:  &fault.TickRange{Start: d.EventStart, End: d.EventEnd, Base: "1000/1"},
				Detail: fmt.Sprintf("no subtitle cue anchors dialogue line %q", d.Anchor)})
			continue
		}
		diff := abs64(cue.Start - d.EventStart)
		if diff > maxErr {
			maxErr = diff
		}
		if diff > tol {
			rep.Add(fault.Fault{Kind: fault.KindAlignment, TrackID: fixture.TrackSubtitle, HasTrack: true,
				Ticks:  &fault.TickRange{Start: cue.Start, End: cue.End, Base: "1000/1"},
				Detail: fmt.Sprintf("cue %d for %q is %d ticks off the dialogue line (tolerance %d)", cue.Index, d.Anchor, diff, tol)})
		}
	}
	// Effects: PCM start ticks -> event ticks.
	for _, s := range m.Sounds {
		ev, _, err := timeline.MustRational(fixture.PCMTimescale, 1).ScaleTicks(s.Start, timeline.MustRational(fixture.EventTrackTimescale, 1))
		if err != nil {
			rep.Add(fault.Fault{Kind: fault.KindOverflow, TrackID: fixture.TrackSFX, HasTrack: true, Detail: err.Error()})
			continue
		}
		if diff := abs64(ev - s.EventStart); diff > maxErr {
			maxErr = diff
		}
	}
	// PCM buffer span vs SFX track duration.
	sfx, ok := g.Track(fixture.TrackSFX)
	if ok {
		tern, ar := audio.Align(pcm.Frames, f, sfx.Timescale, sfx.StartTick, sfx.DurationTicks, tol)
		if tern > maxErr {
			maxErr = tern
		}
		rep.Faults = append(rep.Faults, ar.Faults...)
	}
	// Cross-track anchor check on the graph itself.
	anchors := make([]timeline.Anchor, 0, len(m.Dialogue))
	for _, d := range m.Dialogue {
		want, _, err := timeline.MustRational(fixture.EventTrackTimescale, 1).ScaleTicks(d.EventStart, g.Master)
		if err != nil {
			rep.Add(fault.Fault{Kind: fault.KindOverflow, TrackID: fixture.TrackDialogue, HasTrack: true, Detail: err.Error()})
			continue
		}
		anchors = append(anchors, timeline.Anchor{Name: d.Anchor, Track: fixture.TrackAudio, Tick: d.Start,
			Expects: fixture.TrackDialogue, Want: want})
	}
	graphErr, grep := g.Align(anchors)
	if graphErr > maxErr {
		maxErr = graphErr
	}
	rep.Faults = append(rep.Faults, grep.Faults...)
	return rep, maxErr
}

// medianKeyframePTS returns the median presentation-time spacing between
// consecutive keyframe index rows, in video ticks. Zero when there is not
// enough information.
func medianKeyframePTS(idx index.Index) int64 {
	var spans []int64
	prev := int64(-1)
	for _, e := range idx.Entries {
		if prev >= 0 {
			spans = append(spans, e.PTS-prev)
		}
		prev = e.PTS
	}
	if len(spans) == 0 {
		return 0
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i] < spans[j] })
	return spans[len(spans)/2]
}

// intervalDeviation reports the deviation of the largest keyframe byte
// interval from the smallest, so the summary can show khframe spacing.
func intervalDeviation(scan bitstream.ScanResult) int64 {
	var prev int64 = -1
	var minI, maxI int64
	for _, u := range scan.Units {
		if !u.Keyframe {
			continue
		}
		if prev >= 0 {
			d := u.Start - prev
			if minI == 0 || d < minI {
				minI = d
			}
			if d > maxI {
				maxI = d
			}
		}
		prev = u.Start
	}
	return maxI - minI
}

func probeMP4(data []byte) (mp4probe.Struct, fault.Report) {
	return mp4probe.Probe(bytes.NewReader(data))
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
