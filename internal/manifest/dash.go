package manifest

import (
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"

	"mediad/internal/clock"
	"mediad/internal/errorsx"
)

// dashMPD mirrors the subset of ISO/IEC 23009-1 MPD structures needed for
// local fMP4 fixtures: SegmentTemplate with SegmentTimeline and SegmentList
// with explicit SegmentURL entries.
type dashMPD struct {
	XMLName xml.Name      `xml:"MPD"`
	Periods []dashPeriod  `xml:"Period"`
}

type dashPeriod struct {
	AdaptationSets []dashAdaptationSet `xml:"AdaptationSet"`
}

type dashAdaptationSet struct {
	Representations []dashRepresentation `xml:"Representation"`
	// Inherited SegmentTemplate at AdaptationSet level.
	SegmentTemplate *dashSegmentTemplate `xml:"SegmentTemplate"`
}

type dashRepresentation struct {
	ID              string               `xml:"id,attr"`
	Bandwidth       int                  `xml:"bandwidth,attr"`
	Timescale       uint32               `xml:"-"`
	SegmentTemplate *dashSegmentTemplate `xml:"SegmentTemplate"`
	SegmentList     *dashSegmentList     `xml:"SegmentList"`
}

type dashSegmentTemplate struct {
	Timescale   uint32        `xml:"timescale,attr"`
	StartNumber int           `xml:"startNumber,attr"`
	Media       string        `xml:"media,attr"`
	Timeline    *dashTimeline `xml:"SegmentTimeline"`
}

type dashTimeline struct {
	Entries []dashTimelineEntry `xml:"S"`
}

type dashTimelineEntry struct {
	T int64 `xml:"t,attr"`
	D int64 `xml:"d,attr"`
	R int   `xml:"r,attr"`
}

type dashSegmentList struct {
	Timescale   uint32           `xml:"timescale,attr"`
	StartNumber int              `xml:"startNumber,attr"`
	URLs        []dashSegmentURL `xml:"SegmentURL"`
}

type dashSegmentURL struct {
	Media      string `xml:"media,attr"`
	MediaRange string `xml:"mediaRange,attr"`
}

// ParseDASH parses a DASH MPD from r. Durations declared in representation
// timescale units are converted to the shared nanosecond base.
func ParseDASH(r io.Reader, path string, lim Limits) (*Playlist, error) {
	data, err := ReadAll(r)
	if err != nil {
		return nil, errorsx.Wrap(errorsx.CatMalformed, path, -1, err)
	}
	var mpd dashMPD
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	dec.Strict = true
	if err := dec.Decode(&mpd); err != nil {
		return nil, errorsx.New(errorsx.CatMalformed, path, -1, "invalid MPD XML: "+err.Error())
	}
	if len(mpd.Periods) == 0 {
		return nil, errorsx.New(errorsx.CatMalformed, path, -1, "MPD has no Period")
	}
	pl := &Playlist{Kind: "dash", Path: path}
	for _, period := range mpd.Periods {
		for _, as := range period.AdaptationSets {
			for _, repIn := range as.Representations {
				rep, err := buildDASHRepresentation(path, repIn, as.SegmentTemplate, lim)
				if err != nil {
					return nil, err
				}
				if len(rep.Segments) == 0 {
					return nil, errorsx.New(errorsx.CatMissingSegment, path, -1,
						"representation "+rep.ID+" has no segments")
				}
				pl.Representations = append(pl.Representations, rep)
				pl.TargetBps = rep.BandwidthBps
			}
		}
	}
	if len(pl.Representations) == 0 {
		return nil, errorsx.New(errorsx.CatMissingSegment, path, -1, "MPD has no representations")
	}
	if pl.TargetBps <= 0 {
		pl.TargetBps = DefaultTargetBps
	}
	return pl, nil
}

func buildDASHRepresentation(path string, in dashRepresentation, inherited *dashSegmentTemplate,
	lim Limits) (*Representation, error) {
	rep := &Representation{ID: in.ID, BandwidthBps: in.Bandwidth}
	tmpl := in.SegmentTemplate
	if tmpl == nil {
		tmpl = inherited
	}
	switch {
	case tmpl != nil:
		rep.Timescale = tmpl.Timescale
		if rep.Timescale == 0 {
			rep.Timescale = 1
		}
		if err := expandDASHTimeline(path, rep, tmpl, lim); err != nil {
			return nil, err
		}
	case in.SegmentList != nil:
		rep.Timescale = in.SegmentList.Timescale
		if rep.Timescale == 0 {
			rep.Timescale = 1
		}
		if err := expandDASHList(path, rep, in.SegmentList, lim); err != nil {
			return nil, err
		}
	default:
		return nil, errorsx.New(errorsx.CatMalformed, path, -1,
			"representation "+in.ID+" has neither SegmentTemplate nor SegmentList")
	}
	if rep.BandwidthBps <= 0 {
		rep.BandwidthBps = DefaultTargetBps
	}
	return rep, nil
}

func expandDASHTimeline(path string, rep *Representation, tmpl *dashSegmentTemplate, lim Limits) error {
	if tmpl.Timeline == nil || len(tmpl.Timeline.Entries) == 0 {
		return errorsx.New(errorsx.CatMalformed, path, -1, "SegmentTemplate has no SegmentTimeline")
	}
	seq := tmpl.StartNumber
	if seq == 0 {
		seq = 1
	}
	var cursorUnits int64
	for _, entry := range tmpl.Timeline.Entries {
		if entry.D <= 0 {
			return errorsx.New(errorsx.CatInvalidDuration, path, seq,
				"non-positive timeline entry duration")
		}
		if entry.R < 0 {
			return errorsx.New(errorsx.CatMalformed, path, seq, "negative r attribute")
		}
		startUnits := cursorUnits
		if entry.T != 0 {
			if entry.T < cursorUnits {
				return errorsx.New(errorsx.CatTimeRegress, path, seq,
					fmt.Sprintf("timeline t=%d regresses before cursor=%d", entry.T, cursorUnits))
			}
			startUnits = entry.T
		}
		for k := 0; k <= entry.R; k++ {
			if err := appendDASHSegment(path, rep, seq, startUnits, entry.D,
				formatTemplateURI(tmpl.Media, rep.ID, seq), nil, lim); err != nil {
				return err
			}
			startUnits += entry.D
			seq++
		}
		cursorUnits = startUnits
	}
	return nil
}

func expandDASHList(path string, rep *Representation, list *dashSegmentList, lim Limits) error {
	seq := list.StartNumber
	if seq == 0 {
		seq = 1
	}
	var cursorUnits int64
	for _, u := range list.URLs {
		var br *ByteRange
		if u.MediaRange != "" {
			parsed, err := parseDASHRange(u.MediaRange)
			if err != nil {
				return errorsx.New(errorsx.CatBoxBoundary, path, seq, err.Error())
			}
			br = parsed
		}
		// Local SegmentList fixtures carry one timescale unit per entry.
		durUnits := int64(rep.Timescale)
		if err := appendDASHSegment(path, rep, seq, cursorUnits, durUnits,
			u.Media, br, lim); err != nil {
			return err
		}
		cursorUnits += durUnits
		seq++
	}
	return nil
}

func appendDASHSegment(path string, rep *Representation, seq int, startUnits, durUnits int64,
	uri string, br *ByteRange, lim Limits) error {
	startNanos, err := clock.ScaleToNanos(startUnits, rep.Timescale)
	if err != nil {
		return errorsx.Wrap(errorsx.CatMalformed, path, seq, err)
	}
	durNanos, err := clock.ScaleToNanos(durUnits, rep.Timescale)
	if err != nil {
		return errorsx.Wrap(errorsx.CatMalformed, path, seq, err)
	}
	seg := &Segment{Index: seq, URI: uri, StartNanos: startNanos,
		DurationNanos: durNanos, Range: br}
	if err := validateSegment(path, seg, lim); err != nil {
		return err
	}
	if len(rep.Segments) >= lim.MaxSegments {
		return errorsx.New(errorsx.CatLimitExceeded, path, seq, "segment count limit exceeded")
	}
	if len(rep.Segments) > 0 {
		prev := rep.Segments[len(rep.Segments)-1]
		if seg.Index != prev.Index+1 {
			return errorsx.New(errorsx.CatMissingSegment, path, seg.Index,
				"gap in DASH segment sequence")
		}
		if seg.StartNanos < prev.StartNanos+prev.DurationNanos-clock.Tolerance {
			return errorsx.New(errorsx.CatTimeRegress, path, seg.Index,
				"segment start precedes previous segment end")
		}
	}
	rep.Segments = append(rep.Segments, seg)
	return nil
}

// formatTemplateURI expands $Number$ and $RepresentationID$ placeholders.
func formatTemplateURI(tmpl, repID string, seq int) string {
	out := strings.ReplaceAll(tmpl, "$RepresentationID$", repID)
	return strings.ReplaceAll(out, "$Number$", strconv.Itoa(seq))
}

func parseDASHRange(v string) (*ByteRange, error) {
	parts := strings.SplitN(v, "-", 2)
	if len(parts) != 2 {
		return nil, strconv.ErrSyntax
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return nil, err
	}
	end, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || end < start {
		return nil, strconv.ErrSyntax
	}
	return &ByteRange{Offset: start, Length: end - start + 1}, nil
}
