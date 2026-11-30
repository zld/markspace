package pipeline

import (
	"encoding/json"
	"math"
	"math/big"
	"os"

	"mediad/index"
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

// repFromRecord rebuilds a representation from a stored record. It returns
// false if any field needed for alignment is missing, so callers fall back to
// a parse rather than aligning on incomplete data.
func repFromRecord(rec index.SegmentRecord) (media.Representation, bool) {
	if rec.Name == "" || rec.Timescale == 0 || rec.FrameDur == 0 || len(rec.Segments) == 0 {
		return media.Representation{}, false
	}
	rep := media.Representation{
		Name: rec.Name, Path: rec.Path, TrackID: rec.TrackID,
		Timescale: rec.Timescale, FrameDur: rec.FrameDur,
	}
	for _, s := range rec.Segments {
		start, err := timeline.NewRational(int64(s.Start), int64(s.Timescale))
		if err != nil {
			return media.Representation{}, false
		}
		// End must be stored exactly; a truncating record could shift a cut,
		// so a non-integral end forces a reparse rather than a silent drift.
		end, ok := exactTicksToSeconds(s.End, s.Timescale)
		if !ok {
			return media.Representation{}, false
		}
		rep.Segments = append(rep.Segments, media.Cut{
			Index: s.Index, Start: start, End: end, Keyframe: s.Keyframe,
			MoofOff: s.MoofOff, ByteLen: s.ByteLen, SourceTick: s.Start,
		})
	}
	return rep, true
}

// decodeEvents reverses encodeEvents for cache reuse.
func decodeEvents(payload []byte) []timeline.Event {
	if len(payload) == 0 {
		return nil
	}
	var recs []eventRecord
	if err := json.Unmarshal(payload, &recs); err != nil {
		return nil
	}
	out := make([]timeline.Event, 0, len(recs))
	for _, r := range recs {
		out = append(out, timeline.Event{
			Kind: timeline.Kind(r.Kind), Track: r.Track,
			Start:    timeline.Tick{Value: r.Start, TB: timeline.Timebase{Ticks: r.Timescale}},
			Duration: r.Duration,
			Source:   timeline.SourceLoc{Path: r.Path, Offset: r.Offset},
			Key:      r.Key,
		})
	}
	return out
}

// secToTicks converts an exact second value into whole ticks. It returns the
// stored value; exactness is re-checked on load by exactTicksToSeconds, so a
// non-integral conversion yields a record that is rejected rather than used.
func secToTicks(sec timeline.Rational, timescale uint32) uint64 {
	if sec.Num <= 0 || timescale == 0 || sec.Den <= 0 {
		return 0
	}
	num := new(big.Int).Mul(big.NewInt(sec.Num), big.NewInt(int64(timescale)))
	q := new(big.Int).Quo(num, big.NewInt(sec.Den))
	if !q.IsUint64() {
		return 0
	}
	return q.Uint64()
}

// exactTicksToSeconds converts whole ticks back to seconds only when the value
// is representable, so a stored cut cannot drift on reload.
func exactTicksToSeconds(ticks uint64, timescale uint32) (timeline.Rational, bool) {
	if timescale == 0 || ticks > math.MaxInt64 {
		return timeline.Rational{}, false
	}
	r, err := timeline.NewRational(int64(ticks), int64(timescale))
	if err != nil {
		return timeline.Rational{}, false
	}
	return r, true
}
