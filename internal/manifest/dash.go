package manifest

import (
	"context"
	"encoding/xml"
	"os"
	"strings"

	"archive-lab/internal/media"
)

// ParseDASH reads a local DASH MPD. The supported subset is Period /
// AdaptationSet / Representation with SegmentTemplate (fixed duration or
// SegmentTimeline). Anything missing, a zero timescale or an illegal
// duration aborts with a locatable error before any playlist is returned.
func ParseDASH(ctx context.Context, root, path string) (*Playlist, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, media.Locate("dash", media.Location{Path: path}, err, "read MPD")
	}
	lineAt := buildOffsetLineIndex(data)
	currentScanPath = path
	locOffset := func(off int64, detail string) media.Location {
		return media.Location{Path: path, Line: lineAt(off), ByteOffset: off}
	}

	var rootEl dashMPD
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	dec.Strict = true
	if err := dec.Decode(&rootEl); err != nil {
		off := dec.InputOffset()
		return nil, media.Locate("dash", locOffset(off, ""), media.ErrInvalidDuration,
			"malformed MPD: "+err.Error())
	}
	if len(rootEl.Periods) == 0 {
		return nil, media.Locate("dash", media.Location{Path: path, Line: 1},
			media.ErrInvalidDuration, "MPD has no Period")
	}

	pl := &Playlist{Kind: KindDASH, Path: path, Independent: true}
	for _, p := range rootEl.Periods {
		periodUnits, hasPeriodDur := int64(0), p.Duration != ""
		if hasPeriodDur {
			periodUnits, err = parseXSDurationNanos(p.Duration)
			if err != nil {
				return nil, media.Locate("dash", locOffset(0, ""), err, "illegal Period duration")
			}
		}
		for _, as := range p.AdaptationSets {
			for _, rep := range as.Representations {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				tpl := mergeTemplates(as.SegmentTemplate, rep.SegmentTemplate)
				r, err := buildDASHRep(root, path, rep, as, tpl, periodUnits, hasPeriodDur, lineAt, &pl.ReferencedFiles)
				if err != nil {
					return nil, err
				}
				pl.Representations = append(pl.Representations, r)
			}
		}
	}
	if len(pl.Representations) == 0 {
		return nil, media.Locate("dash", media.Location{Path: path, Line: 1},
			media.ErrInvalidDuration, "MPD contains no Representation")
	}
	pl.ReferencedFiles = dedupRefs(pl.ReferencedFiles)
	return pl, nil
}

type dashMPD struct {
	XMLName                   xml.Name     `xml:"MPD"`
	Type                      string       `xml:"type,attr"`
	MediaPresentationDuration string       `xml:"mediaPresentationDuration,attr"`
	Periods                   []dashPeriod `xml:"Period"`
}

type dashPeriod struct {
	Duration       string         `xml:"duration,attr"`
	AdaptationSets []dashAdaptSet `xml:"AdaptationSet"`
}

type dashAdaptSet struct {
	MimeType        string        `xml:"mimeType,attr"`
	Codecs          string        `xml:"codecs,attr"`
	SegmentTemplate *dashTemplate `xml:"SegmentTemplate"`
	Representations []dashRep     `xml:"Representation"`
}

type dashRep struct {
	ID              string        `xml:"id,attr"`
	Bandwidth       int64         `xml:"bandwidth,attr"`
	Codecs          string        `xml:"codecs,attr"`
	MimeType        string        `xml:"mimeType,attr"`
	SegmentTemplate *dashTemplate `xml:"SegmentTemplate"`
}

type dashTemplate struct {
	Timescale       uint32          `xml:"timescale,attr"`
	Duration        int64           `xml:"duration,attr"`
	StartNumber     *uint64         `xml:"startNumber,attr"`
	Media           string          `xml:"media,attr"`
	Initialization  string          `xml:"initialization,attr"`
	SegmentTimeline *dashTimelineEl `xml:"SegmentTimeline"`
}

type dashTimelineEl struct {
	Entries []dashS `xml:"S"`
}

type dashS struct {
	T int64 `xml:"t,attr"`
	D int64 `xml:"d,attr"`
	R int64 `xml:"r,attr"`
}

func mergeTemplates(parent, child *dashTemplate) *dashTemplate {
	if parent == nil {
		return child
	}
	if child == nil {
		return parent
	}
	out := *parent
	if child.Timescale != 0 {
		out.Timescale = child.Timescale
	}
	if child.Duration != 0 {
		out.Duration = child.Duration
	}
	if child.StartNumber != nil {
		out.StartNumber = child.StartNumber
	}
	if child.Media != "" {
		out.Media = child.Media
	}
	if child.Initialization != "" {
		out.Initialization = child.Initialization
	}
	if child.SegmentTimeline != nil {
		out.SegmentTimeline = child.SegmentTimeline
	}
	return &out
}

func buildDASHRep(root, path string, rep dashRep, as dashAdaptSet, tpl *dashTemplate,
	periodNanos int64, hasPeriodDur bool, lineAt func(int64) int, refs *[]string) (*Representation, error) {
	loc := media.Location{Path: path, Line: findAttrLine(`id="` + rep.ID + `"`)}
	if rep.ID == "" {
		return nil, media.Locate("dash", media.Location{Path: path},
			media.ErrInvalidDuration, "Representation without id")
	}
	if tpl == nil {
		return nil, media.Locate("dash", loc, media.ErrInvalidDuration,
			"Representation has no SegmentTemplate")
	}
	if tpl.Timescale == 0 {
		return nil, media.Locate("dash",
			media.Location{Path: path, Line: findAttrLine(`timescale="0"`)},
			media.ErrZeroTimescale, "zero timescale in SegmentTemplate")
	}
	if tpl.Media == "" {
		return nil, media.Locate("dash", loc, media.ErrInvalidDuration,
			"SegmentTemplate without media template")
	}
	tl, err := media.NewTimeline(tpl.Timescale)
	if err != nil {
		return nil, media.Locate("dash", loc, err, "bad timeline")
	}

	var rawUnits []int64
	if tpl.SegmentTimeline != nil {
		for _, s := range tpl.SegmentTimeline.Entries {
			if s.D <= 0 {
				return nil, media.Locate("dash", loc, media.ErrInvalidDuration,
					"SegmentTimeline S@d must be positive")
			}
			repeats := s.R + 1
			if repeats <= 0 {
				return nil, media.Locate("dash", loc, media.ErrInvalidDuration,
					"SegmentTimeline S@r must be >= -1")
			}
			for i := int64(0); i < repeats; i++ {
				rawUnits = append(rawUnits, s.D)
			}
		}
	} else {
		if tpl.Duration <= 0 {
			return nil, media.Locate("dash", loc, media.ErrInvalidDuration,
				"SegmentTemplate needs positive duration or SegmentTimeline")
		}
		if !hasPeriodDur {
			return nil, media.Locate("dash", loc, media.ErrInvalidDuration,
				"fixed-duration template requires Period@duration")
		}
		periodUnits, err := media.NanosToScale(periodNanos, tpl.Timescale)
		if err != nil {
			return nil, media.Locate("dash", loc, err, "period duration conversion")
		}
		count := periodUnits / tpl.Duration
		if periodUnits%tpl.Duration != 0 {
			count++
		}
		for i := int64(0); i < count; i++ {
			rawUnits = append(rawUnits, tpl.Duration)
		}
	}
	if len(rawUnits) == 0 {
		return nil, media.Locate("dash", loc, media.ErrInvalidDuration,
			"representation has no segments")
	}

	// DASH defaults startNumber to 1 only when the attribute is absent.
	var start uint64 = 1
	if tpl.StartNumber != nil {
		start = *tpl.StartNumber
	}
	out := &Representation{
		ID:           rep.ID,
		Codecs:       firstNonEmpty(rep.Codecs, as.Codecs),
		MIMEType:     firstNonEmpty(rep.MimeType, as.MimeType),
		BandwidthBps: rep.Bandwidth,
		Timescale:    tpl.Timescale,
		Loc:          loc,
	}
	for i, units := range rawUnits {
		nanos, err := tl.Add(int64(i), units)
		if err != nil {
			return nil, media.Locate("dash",
				media.Location{Path: path, SegmentSeq: int(start) + i},
				err, "timeline merge failed")
		}
		number := start + uint64(i)
		uriTpl, err := expandTemplate(tpl.Media, rep.ID, number, 0)
		if err != nil {
			return nil, media.Locate("dash", loc, err, "media template")
		}
		uri, err := ResolveUnderRoot(root, path, uriTpl)
		if err != nil {
			return nil, err
		}
		*refs = append(*refs, uri)
		segLoc := media.Location{Path: path, SegmentSeq: int(number)}
		out.Segments = append(out.Segments, Segment{
			Seq: i, URI: uri, DurationNanos: nanos,
			Timescale: tpl.Timescale, RawDuration: units, Loc: segLoc,
		})
	}
	if tpl.Initialization != "" {
		initTpl, err := expandTemplate(tpl.Initialization, rep.ID, 0, 0)
		if err != nil {
			return nil, media.Locate("dash", loc, err, "init template")
		}
		uri, err := ResolveUnderRoot(root, path, initTpl)
		if err != nil {
			return nil, err
		}
		out.InitURI = uri
		*refs = append(*refs, uri)
	}
	return out, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
