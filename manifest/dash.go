package manifest

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"mediasync/model"
)

// dashMPD is the minimal MPD subset covering SegmentTemplate/SegmentTimeline.
type dashMPD struct {
	XMLName xml.Name `xml:"MPD"`
	Periods []struct {
		SegmentTemplate struct {
			Media       string `xml:"media,attr"`
			Timescale   uint32 `xml:"timescale,attr"`
			StartNumber int    `xml:"startNumber,attr"`
			Timeline    struct {
				Segments []struct {
					T int64 `xml:"t,attr"`
					D int64 `xml:"d,attr"`
					R int   `xml:"r,attr"`
				} `xml:"S"`
			} `xml:"SegmentTimeline"`
		} `xml:"SegmentTemplate"`
	} `xml:"Period"`
}

// ParseDASH reads a DASH MPD and expands SegmentTemplate/SegmentTimeline into
// concrete segment references on the unified nanosecond timeline.
func ParseDASH(path string) (*Playlist, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, model.NewError(model.CatMalformedManifest, path, err.Error())
	}
	dir := filepath.Dir(abs)
	raw, err := os.ReadFile(abs)
	if err != nil {
		return nil, model.NewError(model.CatMissingSegment, abs, "cannot open manifest: "+err.Error())
	}
	var doc dashMPD
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return nil, model.NewError(model.CatMalformedManifest, abs, err.Error())
	}
	if len(doc.Periods) == 0 {
		return nil, model.NewError(model.CatMalformedManifest, abs, "MPD contains no Period")
	}
	tpl := doc.Periods[0].SegmentTemplate
	if tpl.Media == "" {
		return nil, model.NewError(model.CatMalformedManifest, abs,
			"SegmentTemplate missing media pattern")
	}
	if !strings.Contains(tpl.Media, "$Number") && !strings.Contains(tpl.Media, "$Time") {
		return nil, model.NewError(model.CatMalformedManifest, abs,
			"SegmentTemplate media pattern must use $Number$ or $Time$")
	}
	timescale := tpl.Timescale
	if timescale == 0 {
		timescale = 1
	}
	if len(tpl.Timeline.Segments) == 0 {
		return nil, model.NewError(model.CatMalformedManifest, abs,
			"SegmentTimeline contains no S entries")
	}

	pl := &Playlist{Kind: KindDASH, Source: abs, Dir: dir, Timescale: timescale}
	number := tpl.StartNumber
	if number == 0 {
		number = 1
	}
	idx := 0
	var timeCursor int64
	for si, s := range tpl.Timeline.Segments {
		if s.D <= 0 {
			return nil, model.NewError(model.CatInvalidDuration, abs,
				"SegmentTimeline S entry has non-positive d").
				AtOffset(int64(si + 1))
		}
		if si == 0 && s.T > 0 {
			timeCursor = s.T
		}
		repeats := s.R
		if repeats < 0 {
			return nil, model.NewError(model.CatInvalidDuration, abs,
				"SegmentTimeline S entry has negative r").
				AtOffset(int64(si + 1))
		}
		for k := 0; k <= repeats; k++ {
			uri := expandTemplate(tpl.Media, number, timeCursor)
			fp, rerr := resolvePath(dir, uri, abs, si+1)
			if rerr != nil {
				return nil, rerr
			}
			pl.References = append(pl.References, Reference{
				Index:      idx,
				URI:        uri,
				FilePath:   fp,
				StartNS:    ticksToNS128(timeCursor, timescale),
				DurationNS: ticksToNS128(s.D, timescale),
				Source:     abs,
				Line:       si + 1,
			})
			timeCursor += s.D
			number++
			idx++
		}
	}
	return pl, nil
}

func expandTemplate(pattern string, number int, time int64) string {
	out := pattern
	out = strings.ReplaceAll(out, "$Number$", strconv.Itoa(number))
	out = strings.ReplaceAll(out, "$Time$", strconv.FormatInt(time, 10))
	out = strings.ReplaceAll(out, "$$", "$")
	return out
}

func ticksToNS128(ticks int64, rate uint32) int64 {
	if rate == 0 {
		return 0
	}
	return ticks * 1_000_000_000 / int64(rate)
}
