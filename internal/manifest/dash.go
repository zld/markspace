package manifest

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"mediarepair/internal/model"
)

// DASH MPD XML structures (static MPD, SegmentTemplate/Timeline only).
type mpdXML struct {
	XMLName xml.Name    `xml:"MPD"`
	Type    string      `xml:"type,attr"`
	Periods []periodXML `xml:"Period"`
}

type periodXML struct {
	AdaptationSets []adaptationSetXML `xml:"AdaptationSet"`
}

type adaptationSetXML struct {
	SegmentTemplate *segmentTemplateXML `xml:"SegmentTemplate"`
	Representations []representationXML `xml:"Representation"`
}

type representationXML struct {
	ID              string              `xml:"id,attr"`
	SegmentTemplate *segmentTemplateXML `xml:"SegmentTemplate"`
}

type segmentTemplateXML struct {
	Timescale   int64               `xml:"timescale,attr"`
	Duration    int64               `xml:"duration,attr"`
	Media       string              `xml:"media,attr"`
	StartNumber int64               `xml:"startNumber,attr"`
	Timeline    *segmentTimelineXML `xml:"SegmentTimeline"`
}

type segmentTimelineXML struct {
	S []sXML `xml:"S"`
}

type sXML struct {
	T int64 `xml:"t,attr"`
	D int64 `xml:"d,attr"`
	R int64 `xml:"r,attr"`
}

// parseDASH parses a static MPD with SegmentTemplate/SegmentTimeline.
func parseDASH(root, path string) (*Playlist, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "cannot read manifest", Err: err}
	}
	var mpd mpdXML
	if err := xml.Unmarshal(data, &mpd); err != nil {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "invalid MPD XML", Err: err}
	}
	if mpd.Type != "" && mpd.Type != "static" {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "only static MPD is supported, got " + mpd.Type}
	}
	pl := &Playlist{Root: root, ManifestPath: path}
	dir := filepath.Dir(path)
	for pi, p := range mpd.Periods {
		for ai, as := range p.AdaptationSets {
			for ri, rep := range as.Representations {
				xpath := fmt.Sprintf("/MPD/Period[%d]/AdaptationSet[%d]/Representation[%d]", pi, ai, ri)
				tpl := rep.SegmentTemplate
				if tpl == nil {
					tpl = as.SegmentTemplate
				}
				if tpl == nil {
					return nil, &model.Error{Stage: model.StageParse, File: path, Track: rep.ID, Reason: "no SegmentTemplate at " + xpath}
				}
				segs, err := expandTemplate(root, dir, path, rep.ID, tpl, xpath, len(pl.Segments))
				if err != nil {
					return nil, err
				}
				pl.Segments = append(pl.Segments, segs...)
			}
		}
	}
	if len(pl.Segments) == 0 {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "no segments in MPD"}
	}
	return pl, nil
}

// expandTemplate expands one representation's SegmentTemplate into segment
// references, checking existence of each referenced file.
func expandTemplate(root, dir, mpdPath, repID string, tpl *segmentTemplateXML, xpath string, base int) ([]SegmentRef, error) {
	ts := tpl.Timescale
	if ts <= 0 {
		ts = 1
	}
	tbase := model.Timebase{Num: 1, Den: ts}
	type entry struct {
		num  int64
		dur  model.Instant
		time int64
	}
	var entries []entry
	if tpl.Timeline != nil && len(tpl.Timeline.S) > 0 {
		var t int64
		for _, s := range tpl.Timeline.S {
			if s.T != 0 {
				t = s.T
			}
			if s.D <= 0 {
				return nil, &model.Error{Stage: model.StageParse, File: mpdPath, Track: repID, Reason: "non-positive S@d at " + xpath + "/SegmentTemplate/SegmentTimeline"}
			}
			reps := s.R
			if reps < 0 {
				return nil, &model.Error{Stage: model.StageParse, File: mpdPath, Track: repID, Reason: "negative S@r (open-ended) not supported at " + xpath}
			}
			for k := int64(0); k <= reps; k++ {
				entries = append(entries, entry{dur: model.Instant{Ticks: s.D, Base: tbase}, time: t})
				t += s.D
			}
		}
	} else if tpl.Duration > 0 {
		return nil, &model.Error{Stage: model.StageParse, File: mpdPath, Track: repID, Reason: "SegmentTemplate@duration without SegmentTimeline is not supported at " + xpath}
	} else {
		return nil, &model.Error{Stage: model.StageParse, File: mpdPath, Track: repID, Reason: "SegmentTemplate has neither duration nor SegmentTimeline at " + xpath}
	}
	start := tpl.StartNumber
	if start == 0 {
		start = 1
	}
	var out []SegmentRef
	for i, e := range entries {
		num := start + int64(i)
		name := tpl.Media
		name = strings.ReplaceAll(name, "$RepresentationID$", repID)
		name = strings.ReplaceAll(name, "$Number$", strconv.FormatInt(num, 10))
		name = strings.ReplaceAll(name, "$Time$", strconv.FormatInt(e.time, 10))
		if strings.Contains(name, "$") {
			return nil, &model.Error{Stage: model.StageParse, File: mpdPath, Track: repID, Reason: "unsupported template variable in " + name}
		}
		uri, err := resolveRef(root, dir, name)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(uri); err != nil {
			return nil, &model.Error{Stage: model.StageParse, File: mpdPath, Track: repID, Reason: "segment not found: " + name + " (referenced at " + xpath + ")"}
		}
		out = append(out, SegmentRef{
			URI: uri, Track: repID, Duration: e.dur, Index: base + i, XMLPath: xpath,
		})
	}
	return out, nil
}
