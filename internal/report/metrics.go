// Package report computes the verification values printed after a rebuild:
// parse round-trip consistency, keyframe index hit rate, gap/duplicate
// counters, per-fragment and whole-index hashes, and checkpoint recovery.
// All rates are derived from counts, never rounded inside time math.
package report

import (
	"rtrepair/internal/batch"
	"rtrepair/internal/index"
	"rtrepair/internal/model"
	"rtrepair/internal/mp4"
)

// Metrics is the full set of verification values for one run.
type Metrics struct {
	TotalEntries    int
	RoundTrip       float64
	KeyframeHit     float64
	KeyframesTotal  int
	KeyframesHit    int
	Gaps            uint64
	Duplicates      uint64
	Late            uint64
	Wraps           uint64
	SourceSwitches  int
	ClockRewinds    int
	IngestErrors    int
	MP4Problems     int
	Chunks          int
	ResumedChunks   int
	ChunkHashes     []string
	ContentHash     string
	TimelineSeconds float64
}

// FromBuildAndStore computes metrics from the repaired build and the written
// index store. The store is read back so round-trip reflects actual bytes.
func FromBuildAndStore(b *batch.BuildResult, store *index.Store, resumed int) (*Metrics, error) {
	m := &Metrics{
		TotalEntries:  len(b.Entries),
		Gaps:          b.Stats.Gaps,
		Duplicates:    b.Stats.Duplicates,
		Late:          b.Stats.Late,
		Wraps:         b.Stats.Wraps,
		IngestErrors:  len(b.Stats.IngestErrors),
		ResumedChunks: resumed,
	}
	for _, bn := range b.Boundaries {
		switch bn.Kind {
		case "source_switch":
			m.SourceSwitches++
		case "clock_rewind":
			m.ClockRewinds++
		}
	}
	if b.Scan != nil {
		m.MP4Problems = len(b.Scan.Problems)
	}
	m.KeyframesTotal, m.KeyframesHit = keyframeStats(b.Entries, b.Scan)
	if m.KeyframesTotal > 0 {
		m.KeyframeHit = float64(m.KeyframesHit) / float64(m.KeyframesTotal)
	}

	if store != nil {
		ok, total, err := roundTrip(store, b.Entries)
		if err != nil {
			return nil, err
		}
		if total > 0 {
			m.RoundTrip = float64(ok) / float64(total)
		}
		m.Chunks = store.CommittedChunks()
		m.ChunkHashes = store.ChunkHashes()
		m.ContentHash = store.ContentHash()
	}
	if len(b.Entries) > 0 {
		last := b.Entries[len(b.Entries)-1]
		m.TimelineSeconds = last.PlayStart.Add(last.PlayDuration).Float64()
	}
	return m, nil
}

// keyframeStats returns (MP4 sync samples, correctly indexed keyframes).
// The denominator is the number of keyframe samples declared by the trace;
// the numerator is how many of those order positions are marked keyframe.
func keyframeStats(entries []model.TimelineEntry, scan *mp4.Scan) (total, hit int) {
	if scan == nil {
		return 0, 0
	}
	order := 0
	for _, frag := range scan.Fragments {
		sync := map[int]struct{}{}
		for _, k := range frag.KeyframeSamples {
			sync[k] = struct{}{}
		}
		for s := 0; s < frag.Samples; s++ {
			if _, isSync := sync[s]; isSync {
				total++
				if order < len(entries) && entries[order].Keyframe {
					hit++
				}
			}
			order++
		}
	}
	return total, hit
}

// roundTrip reads every committed chunk back and compares the decoded entries
// against the matching prefix of the in-memory repaired entries, field by
// field (including rational times and original offsets). On an interrupted
// run only the committed prefix exists, so the rate is computed over what was
// actually indexed rather than the whole timeline.
func roundTrip(store *index.Store, want []model.TimelineEntry) (ok, total int, err error) {
	chunks, err := store.ReadAllEntries()
	if err != nil {
		return 0, 0, err
	}
	var got []index.Entry
	for _, c := range chunks {
		got = append(got, c...)
	}
	total = len(got)
	if total == 0 {
		return 0, 0, nil
	}
	if total > len(want) {
		return 0, total, nil
	}
	for i := 0; i < total; i++ {
		if entriesEqual(got[i], want[i]) {
			ok++
		}
	}
	return ok, total, nil
}

func entriesEqual(g index.Entry, w model.TimelineEntry) bool {
	return g.OrderIndex == uint32(w.OrderIndex) &&
		g.ExtendedSeq == w.ExtendedSeq &&
		g.RTPTimestamp == w.RTPTimestamp &&
		g.Source == w.Source &&
		g.ClockRate == w.ClockRate &&
		g.EventOffset == w.EventOffset &&
		g.PlayStartNum == w.PlayStart.Num() &&
		g.PlayStartDen == w.PlayStart.Den() &&
		g.PlayDurNum == w.PlayDuration.Num() &&
		g.PlayDurDen == w.PlayDuration.Den() &&
		g.MP4MoofOffset == w.MP4MoofOffset &&
		g.Keyframe == w.Keyframe
}

// FragmentHashes returns stable per-fragment SHA-256 hashes from an MP4 scan
// by reusing the index chunk hashes when fragments map 1:1; otherwise it hashes
// the fragment timing tuple.
func FragmentHashes(scan *mp4.Scan) []string {
	if scan == nil {
		return nil
	}
	out := make([]string, 0, len(scan.Fragments))
	for _, f := range scan.Fragments {
		out = append(out, fragmentHash(f))
	}
	return out
}
