// Package subtitle parses subtitle cues and binds them to the explicit track
// graph so missing anchors, inverted durations and over-tolerance offsets are
// reported with both a track and a time range.
package subtitle

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"

	"mediasync/internal/fault"
	"mediasync/internal/timeline"
)

// MaxCues bounds how many cues one file may contribute.
const MaxCues = 1 << 16

// Cue is one subtitle cue in milliseconds on its own track.
type Cue struct {
	Index int    `json:"index"`
	Start int64  `json:"start_ms"`
	End   int64  `json:"end_ms"`
	Text  string `json:"text"`
	// Anchor names the dialogue line this cue is expected to track. An empty
	// anchor means the cue stands alone.
	Anchor string `json:"anchor,omitempty"`
	Track  uint32 `json:"track"`
}

// Document is a parsed subtitle file.
type Document struct {
	Track  uint32       `json:"track"`
	Cues   []Cue        `json:"cues"`
	Faults fault.Report `json:"faults"`
}

// ParseSRT reads SubRip cues. A cue block is "index", "start --> end",
// payload lines, blank line. A payload line of the form "#anchor:name" binds
// the cue to a dialogue anchor and is not rendered. Cues are assigned to
// track; malformed blocks are reported and skipped without aborting the parse.
func ParseSRT(r io.Reader, track uint32) (Document, error) {
	doc := Document{Track: track, Faults: fault.Report{Stage: "subtitle"}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	var text []string
	var pending *Cue
	flush := func() {
		if pending == nil {
			return
		}
		pending.Text = strings.TrimSpace(strings.Join(text, "\n"))
		pending.Track = track
		doc.Cues = append(doc.Cues, *pending)
		pending, text = nil, nil
	}
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if pending == nil {
			// Expect an index line; tolerate a missing one by treating the
			// line as either index or timing.
			if start, end, ok := parseTiming(line); ok {
				pending = &Cue{Index: len(doc.Cues) + 1, Start: start, End: end}
				continue
			}
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				// Comments may appear between cues.
				continue
			}
			if _, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
				continue // cue number, validated when timing arrives
			}
			doc.Faults.Add(fault.Fault{Kind: fault.KindMissingAnchor,
				TrackID: track, HasTrack: true,
				Detail: fmt.Sprintf("line %d: cue text before any timing line", lineNo)})
			continue
		}
		if start, end, ok := parseTiming(line); ok {
			// A cue had no blank line before the next timing block.
			doc.Faults.Add(fault.Fault{Kind: fault.KindIncompleteHeader,
				TrackID: track, HasTrack: true,
				Detail: fmt.Sprintf("line %d: cue terminated by a new timing line", lineNo)})
			flush()
			pending = &Cue{Index: len(doc.Cues) + 1, Start: start, End: end}
			continue
		}
		if strings.HasPrefix(line, "#anchor:") {
			pending.Anchor = strings.TrimSpace(strings.TrimPrefix(line, "#anchor:"))
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			// Non-anchor comment lines annotate the fixture and are not
			// rendered as dialogue text.
			continue
		}
		text = append(text, line)
	}
	flush()
	if err := sc.Err(); err != nil {
		return doc, fmt.Errorf("subtitle: read: %w", err)
	}
	if len(doc.Cues) > MaxCues {
		doc.Cues = doc.Cues[:MaxCues]
		doc.Faults.Add(fault.Fault{Kind: fault.KindIllegalLength, TrackID: track, HasTrack: true,
			Detail: fmt.Sprintf("cue count capped at %d", MaxCues)})
	}
	for i := range doc.Cues {
		doc.Cues[i].Index = i + 1
	}
	return doc, nil
}

// parseTiming accepts "HH:MM:SS,mmm --> HH:MM:SS,mmm".
func parseTiming(line string) (start, end int64, ok bool) {
	parts := strings.Split(line, "-->")
	if len(parts) != 2 {
		return 0, 0, false
	}
	s, err := parseClock(parts[0])
	if err != nil {
		return 0, 0, false
	}
	e, err := parseClock(parts[1])
	if err != nil {
		return 0, 0, false
	}
	return s, e, true
}

func parseClock(s string) (int64, error) {
	s = strings.TrimSpace(s)
	fields := strings.Fields(s)
	if len(fields) != 1 {
		return 0, fmt.Errorf("bad timestamp %q", s)
	}
	s = strings.Replace(fields[0], ",", ".", 1)
	sign := int64(1)
	if strings.HasPrefix(s, "-") {
		sign = -1
		s = s[1:]
	}
	hm := strings.Split(s, ":")
	if len(hm) != 3 {
		return 0, fmt.Errorf("bad timestamp %q", s)
	}
	h, err1 := strconv.ParseInt(hm[0], 10, 64)
	m, err2 := strconv.ParseInt(hm[1], 10, 64)
	sec, err3 := strconv.ParseFloat(hm[2], 64)
	if err1 != nil || err2 != nil || err3 != nil || m < 0 || m > 59 || sec < 0 || sec >= 60 {
		return 0, fmt.Errorf("bad timestamp %q", s)
	}
	ms := h*3600000 + m*60000 + int64(sec*1000+0.5)
	return sign * ms, nil
}

// FormatMS renders milliseconds as SRT clock time.
func FormatMS(ms int64) string {
	sign := ""
	if ms < 0 {
		sign = "-"
		ms = -ms
	}
	return fmt.Sprintf("%s%02d:%02d:%02d,%03d", sign, ms/3600000, (ms/60000)%60, (ms/1000)%60, ms%1000)
}

// Bind attaches each cue to the subtitle track and returns faults for cues
// whose interval is inverted or falls outside the track.
func (d *Document) Bind(g *timeline.Graph) fault.Report {
	rep := fault.Report{Stage: "subtitle"}
	rep.Faults = append(rep.Faults, d.Faults.Faults...)
	t, ok := g.Track(d.Track)
	if !ok {
		rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: d.Track, HasTrack: true,
			Detail: "subtitle document references a track absent from the graph"})
		return rep
	}
	base := t.Timescale.String()
	for _, c := range d.Cues {
		tr := fault.TickRange{Start: c.Start, End: c.End, Base: base}
		if c.End < c.Start {
			rep.Add(fault.Fault{Kind: fault.KindNegativeDuration, TrackID: d.Track, HasTrack: true,
				Ticks: &tr, Detail: fmt.Sprintf("cue %d has negative duration %d", c.Index, c.End-c.Start)})
			continue
		}
		if c.Start < t.StartTick || c.End > t.EndTick() {
			rep.Add(fault.Fault{Kind: fault.KindAlignment, TrackID: d.Track, HasTrack: true,
				Ticks: &tr, Detail: fmt.Sprintf("cue %d lies outside track extent [%d,%d)", c.Index, t.StartTick, t.EndTick())})
		}
	}
	return rep
}

// AnchorRef names a point on the dialogue track, in that track's own ticks.
type AnchorRef struct {
	Name string
	Tick int64
}

// MatchAnchors aligns anchored cues with dialogue lines. Each cue carrying a
// non-empty Anchor must find a matching ref; its subtitle start is compared
// with the ref's position converted onto the master timeline and back into
// subtitle ticks. Missing refs and offsets beyond tolerance are reported with
// the subtitle track and the cue's tick range. maxErr is the largest absolute
// offset seen, in subtitle ticks.
func (d *Document) MatchAnchors(g *timeline.Graph, dialogueTrack uint32, refs []AnchorRef, tolerance int64) (maxErr int64, rep fault.Report) {
	rep.Stage = "subtitle"
	subTrack, ok := g.Track(d.Track)
	if !ok {
		rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: d.Track, HasTrack: true,
			Detail: "subtitle track missing while matching anchors"})
		return 0, rep
	}
	dTrack, ok := g.Track(dialogueTrack)
	if !ok {
		rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: d.Track, HasTrack: true,
			Detail: "dialogue track missing while matching anchors"})
		return 0, rep
	}
	byName := make(map[string]int64, len(refs))
	for _, r := range refs {
		byName[r.Name] = r.Tick
	}
	for _, c := range d.Cues {
		if c.Anchor == "" {
			continue
		}
		ticks, ok := byName[c.Anchor]
		if !ok {
			rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: d.Track, HasTrack: true,
				Ticks:  &fault.TickRange{Start: c.Start, End: c.End, Base: subTrack.Timescale.String()},
				Detail: fmt.Sprintf("cue %d anchors %q, which has no dialogue line", c.Index, c.Anchor)})
			continue
		}
		master, _, err := dTrack.Timescale.ScaleTicks(ticks, g.Master)
		if err != nil {
			rep.Add(fault.Fault{Kind: fault.KindOverflow, TrackID: dialogueTrack, HasTrack: true,
				Detail: fmt.Sprintf("anchor %q: %v", c.Anchor, err)})
			continue
		}
		want, _, err := g.Master.ScaleTicks(master, subTrack.Timescale)
		if err != nil {
			rep.Add(fault.Fault{Kind: fault.KindOverflow, TrackID: d.Track, HasTrack: true,
				Detail: fmt.Sprintf("cue %d: %v", c.Index, err)})
			continue
		}
		diff := c.Start - want
		if diff < 0 {
			diff = -diff
		}
		if diff > maxErr {
			maxErr = diff
		}
		if diff > tolerance {
			rep.Add(fault.Fault{Kind: fault.KindAlignment, TrackID: d.Track, HasTrack: true,
				Ticks:  &fault.TickRange{Start: c.Start, End: c.End, Base: subTrack.Timescale.String()},
				Detail: fmt.Sprintf("cue %d anchored to %q is %d ticks off (tolerance %d)", c.Index, c.Anchor, diff, tolerance)})
		}
	}
	return maxErr, rep
}
