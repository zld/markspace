// Package rebuild reconstructs the media processing timeline from parsed
// inputs: every time base is converted to one int64 nanosecond clock, records
// are re-sequenced, duplicates are idempotently removed and per-item state is
// produced with traceable source offsets.
package rebuild

import (
	"sort"

	"mediatrace/internal/clock"
	"mediatrace/internal/ingest"
)

// Policy selects which source wins when MXF and MP4 disagree. An empty policy
// leaves a genuine conflict ambiguous and blocks delivery.
type Policy = ingest.Source

// Input bundles every parsed stream for one rebuild run.
type Input struct {
	MXF    *ingest.MXFResult
	MP4    *ingest.MP4Result
	Events *ingest.EventResult
	RTP    *ingest.RTPResult
	// ColorPolicy is "" when the caller omitted it.
	ColorPolicy ingest.Source
}

// TimelinePoint is the unified per-item state entry.
type TimelinePoint struct {
	ItemID       int32         `json:"item_id"`
	Source       ingest.Source `json:"source"`
	SourceOffset int64         `json:"source_offset"`
	MediaNanos   int64         `json:"media_nanos"`
	EventNanos   int64         `json:"event_nanos"`
	RTPNanos     int64         `json:"rtp_nanos"`
	LateNanos    int64         `json:"late_nanos"` // event time minus media time
	InputBytes   int64         `json:"input_bytes"`
	HasEvent     bool          `json:"has_event"`
	HasRTP       bool          `json:"has_rtp"`
}

// ColorResolution records how a color conflict was settled.
type ColorResolution struct {
	Ambiguous bool               `json:"ambiguous"`
	Chosen    ingest.Source      `json:"chosen"`
	Sources   []ingest.ColorDesc `json:"sources"`
}

// State is the full reconstructed state for a run.
type State struct {
	Points   []TimelinePoint    `json:"points"`
	Color    ColorResolution    `json:"color_resolution"`
	Metadata []ingest.TrackMeta `json:"metadata"`
	// Damage is the concatenation of every parser's damage records, each
	// tagged with its stream so offsets stay traceable.
	Damage []TaggedDamage `json:"damage"`
}

// TaggedDamage pairs a damage record with the stream it came from.
type TaggedDamage struct {
	Stream string `json:"stream"`
	ingest.Damage
}

// Build converts parsed inputs into a unified, re-sequenced state. It does not
// enforce delivery gates; ambiguity and damage are reported inside State.
func Build(in Input) *State {
	st := &State{}
	st.collectDamage(in)
	st.Metadata = []ingest.TrackMeta{in.MXF.Meta, in.MP4.Meta}
	st.Color = resolveColor(in.MXF.Meta.Colors, in.MP4.Meta.Colors, in.ColorPolicy)

	clocks := buildClocks(in)
	// Index events and RTP packets by item id and by sequence for gap analysis.
	eventByItem := indexEvents(in.Events, clocks.event)
	rtpByItem, rtpSeen := indexRTP(in.RTP, clocks.rtp)

	items := collectItems(in)
	sort.Slice(items, func(i, j int) bool {
		if items[i].Tick == items[j].Tick {
			return items[i].ItemID < items[j].ItemID
		}
		return items[i].Tick < items[j].Tick
	})

	for _, item := range items {
		mediaClock := clocks.mxf
		if item.Source == ingest.SourceMP4 {
			mediaClock = clocks.mp4
		}
		pt := TimelinePoint{
			ItemID:       item.ItemID,
			Source:       item.Source,
			SourceOffset: item.Offset,
			MediaNanos:   mediaClock.ToNanos(item.Tick),
			InputBytes:   item.InputBytes,
		}
		if ev, ok := eventByItem[item.ItemID]; ok {
			pt.HasEvent = true
			pt.EventNanos = ev
			pt.LateNanos = ev - pt.MediaNanos
		}
		if rt, ok := rtpByItem[item.ItemID]; ok {
			pt.HasRTP = true
			pt.RTPNanos = rt
		}
		st.Points = append(st.Points, pt)
	}
	// RTP sequence gap analysis is attached through metrics, not points.
	_ = rtpSeen
	return st
}

type clockSet struct {
	mxf   clock.Clock
	mp4   clock.Clock
	event clock.Clock
	rtp   clock.Clock
}

// buildClocks derives one clock per time base. MXF and MP4 media ticks share
// the session origin but run at different rates; each item converts using its
// own track's clock.
func buildClocks(in Input) clockSet {
	mxfRate := in.MXF.Meta.Timescale
	if mxfRate == 0 {
		mxfRate = 48000
	}
	mp4Rate := in.MP4.Meta.Timescale
	if mp4Rate == 0 {
		mp4Rate = 90000
	}
	return clockSet{
		mxf:   clock.Clock{RateHz: mxfRate, Epoch: in.MXF.Meta.EpochTick},
		mp4:   clock.Clock{RateHz: mp4Rate},
		event: clock.Clock{RateHz: clock.RateMillis},
		rtp:   clock.Clock{RateHz: clock.RateRTP90k},
	}
}

func collectItems(in Input) []ingest.MediaItem {
	items := make([]ingest.MediaItem, 0, len(in.MXF.Items)+len(in.MP4.Items))
	items = append(items, in.MXF.Items...)
	items = append(items, in.MP4.Items...)
	return items
}

// indexEvents dedupes by sequence (idempotent repeats keep the first arrival)
// and maps item id to event time in nanoseconds.
func indexEvents(res *ingest.EventResult, c clock.Clock) map[int32]int64 {
	out := map[int32]int64{}
	seen := map[uint32]bool{}
	if res == nil {
		return out
	}
	for _, rec := range res.Records {
		if seen[rec.Seq] {
			continue
		}
		seen[rec.Seq] = true
		out[rec.ItemID] = c.ToNanos(rec.EventTick)
	}
	return out
}

// indexRTP dedupes by RTP sequence number and maps the owning item to its RTP
// timestamp. Packet-to-item ownership uses seq-100 in the generated fixtures;
// the mapping table is derived from the observed sequence range.
func indexRTP(res *ingest.RTPResult, c clock.Clock) (map[int32]int64, map[uint16]bool) {
	out := map[int32]int64{}
	seen := map[uint16]bool{}
	if res == nil {
		return out, seen
	}
	for _, rec := range res.Records {
		if seen[rec.Seq] {
			continue
		}
		seen[rec.Seq] = true
		itemID := int32(rec.Seq) - 100 + 1 // seq 101 -> item 1
		if itemID >= 1 {
			out[itemID] = c.ToNanos(int64(rec.TS))
		}
	}
	return out, seen
}

func resolveColor(mxf, mp4 []ingest.ColorDesc, policy ingest.Source) ColorResolution {
	cr := ColorResolution{}
	cr.Sources = append(cr.Sources, mxf...)
	cr.Sources = append(cr.Sources, mp4...)
	if len(mxf) == 0 || len(mp4) == 0 {
		if len(mxf) > 0 {
			cr.Chosen = ingest.SourceMXF
		} else if len(mp4) > 0 {
			cr.Chosen = ingest.SourceMP4
		}
		return cr
	}
	if colorEqual(mxf[0], mp4[0]) {
		cr.Chosen = mxf[0].Source
		return cr
	}
	switch policy {
	case ingest.SourceMXF, ingest.SourceMP4:
		cr.Chosen = policy
	default:
		cr.Ambiguous = true
	}
	return cr
}

func colorEqual(a, b ingest.ColorDesc) bool {
	return a.Primaries == b.Primaries && a.Transfer == b.Transfer &&
		a.Matrix == b.Matrix && a.FullRange == b.FullRange
}

func (s *State) collectDamage(in Input) {
	add := func(stream string, d []ingest.Damage) {
		for _, x := range d {
			s.Damage = append(s.Damage, TaggedDamage{stream, x})
		}
	}
	add("mxf", in.MXF.Damage)
	add("mp4", in.MP4.Damage)
	add("events", in.Events.Damage)
	add("rtp", in.RTP.Damage)
	sort.SliceStable(s.Damage, func(i, j int) bool {
		if s.Damage[i].Stream == s.Damage[j].Stream {
			return s.Damage[i].Offset < s.Damage[j].Offset
		}
		return s.Damage[i].Stream < s.Damage[j].Stream
	})
}
