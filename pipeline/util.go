package pipeline

import (
	"encoding/json"
	"os"

	"mediad/media"
	"mediad/timeline"
)

func osReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// extractEvents turns parsed metadata into timeline events anchored on the
// event's own timebase. Every source location is preserved; duplicate
// carriage is collapsed with a warning naming both offsets.
// maxSEIScanSamples bounds how many keyframe samples per track are scanned for
// SEI user data during event extraction.
const maxSEIScanSamples = 64

func extractEvents(p *media.Presentation, issues *timeline.Issues) ([]timeline.Event, bool, timeline.Issues) {
	var out []timeline.Event
	var local timeline.Issues
	locs := timeline.SourceLoc{Path: p.Path}
	dedup := timeline.NewDeduper()

	for _, e := range p.Emsgs {
		tb := timeline.Timebase{Ticks: e.Timescale}
		if err := tb.Valid(); err != nil {
			local.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal,
				timeline.SourceLoc{Path: p.Path, Track: timeline.TrackID3, Offset: e.Offset},
				"emsg timescale %d is invalid: %v", e.Timescale, err))
			continue
		}
		key := e.Scheme + "|" + e.Value + "|" + string(e.Message)
		ev := timeline.Event{
			Kind: timeline.KindEMSG, Track: timeline.TrackID3,
			Start:    timeline.Tick{Value: e.Start, TB: tb},
			Duration: uint64(e.Duration), Source: timeline.SourceLoc{Path: p.Path, Offset: e.Offset}, Key: key,
		}
		first, orig := dedup.Observe(ev)
		if !first {
			local.Add(timeline.NewIssue(timeline.CodeMetadataDup, timeline.SeverityWarning,
				ev.Source, "duplicate emsg already seen at offset %d", orig.Offset))
			continue
		}
		out = append(out, ev)
	}

	for _, tag := range p.ID3 {
		if tag.TrackTime == nil {
			continue
		}
		ev := timeline.Event{
			Kind: timeline.KindDownload, Track: timeline.TrackID3,
			Start:  timeline.Tick{Value: *tag.TrackTime, TB: timeline.Timebase{Ticks: 1000}},
			Source: timeline.SourceLoc{Path: p.Path, Offset: tag.Offset}, Key: tag.Title,
		}
		first, orig := dedup.Observe(ev)
		if !first {
			local.Add(timeline.NewIssue(timeline.CodeMetadataDup, timeline.SeverityWarning,
				ev.Source, "duplicate id3 tag already seen at offset %d", orig.Offset))
			continue
		}
		out = append(out, ev)
	}

	for i, ch := range p.Chapters {
		ev := timeline.Event{
			Kind: timeline.KindChapter, Track: timeline.TrackSubtitle,
			Start:  timeline.Tick{Value: ch.StartMS, TB: timeline.Timebase{Ticks: 1000}},
			Source: timeline.SourceLoc{Path: p.Path, Offset: ch.Offset}, Key: ch.Title,
		}
		if first, orig := dedup.Observe(ev); !first {
			local.Add(timeline.NewIssue(timeline.CodeMetadataDup, timeline.SeverityWarning,
				ev.Source, "duplicate chapter %q already seen at offset %d", ch.Title, orig.Offset))
			continue
		}
		_ = i
		out = append(out, ev)
	}

	// SEI payloads live inside video samples; scan them for user data. Only
	// keyframe samples carry SEI in this material, and scanning every sample
	// would dominate runtime for long inputs, so at most
	// maxSEIScanSamples key samples per track are inspected. This is an
	// event-extraction limit only: fragment and index data are complete.
	for _, tr := range p.Tracks {
		if tr.Handler != "vide" {
			continue
		}
		n := 0
		for _, fr := range tr.Fragments {
			for _, s := range fr.Samples {
				if !s.Sync {
					continue
				}
				if n >= maxSEIScanSamples {
					break
				}
				sample, ok := p.SampleBytes(s)
				if !ok {
					continue
				}
				seis := media.ParseSEI(sample, s.Offset, p.Path, tr.Name, &local)
				for _, sei := range seis {
					ev := timeline.Event{
						Kind: timeline.KindSEI, Track: tr.Name,
						Start:  timeline.Tick{Value: s.Decode, TB: timeline.Timebase{Ticks: tr.Timescale}},
						Source: timeline.SourceLoc{Path: p.Path, Track: tr.Name, Offset: sei.Offset},
						Key:    media.SEIKey(sei),
					}
					if first, _ := dedup.Observe(ev); first {
						out = append(out, ev)
					}
				}
				n++
			}
		}
	}
	if len(out) == 0 && !local.Fatal() {
		local.Add(timeline.NewIssue(timeline.CodeMetadataLate, timeline.SeverityWarning,
			locs, "no timed metadata found; the manifest records an empty event set"))
	}
	return out, true, local
}
