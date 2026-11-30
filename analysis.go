package archive

import "sort"

// Analysis is the scan+validate view of both inputs. It is recomputed
// deterministically on resume; the checkpoint guarantees that already-restored
// intervals are not written twice.
type Analysis struct {
	Media        *ParseResult
	RTP          *RTPResult
	Ordered      []RTPPacket
	RTPAnomalies []AnomalyError
	RTPStats     RTPStats
	InputDigest  string
	validated    bool
}

// ScanInputs parses both input parts and reorders RTP packets. This is the scan
// stage: structural damage becomes anomalies, never an error.
func ScanInputs(f Files, p Params) *Analysis {
	p = p.Normalized()
	media := ParseMediaLimit(f.Media, "media", p.MaxElement)
	rtpParsed := ParseRTPFile(f.RTP, "rtp", p.ClockRate)
	ordered, reorderAnoms, stats := ReorderStream(rtpParsed.Ordered, ReorderOptions{
		WaitWindow: p.WaitWindow,
		ClockRate:  p.ClockRate,
	})
	anoms := append([]AnomalyError(nil), rtpParsed.Anomalies...)
	anoms = append(anoms, reorderAnoms...)
	SortAnomalies(anoms)
	assignStructuralIntervals(media)
	SortAnomalies(media.Anomalies)
	return &Analysis{
		Media: media, RTP: rtpParsed, Ordered: ordered,
		RTPAnomalies: anoms, RTPStats: stats, InputDigest: InputDigest(f),
	}
}

// Validate runs the validate stage: codec configuration and per-block
// integrity. It is idempotent on a fresh Analysis.
func (a *Analysis) Validate() {
	if a == nil || a.validated || a.Media == nil {
		return
	}
	ValidateTracks(a.Media, "media")
	ValidateMedia(a.Media)
	assignStructuralIntervals(a.Media)
	SortAnomalies(a.Media.Anomalies)
	a.validated = true
}

// MediaAnomalies returns media-part anomalies sorted canonically.
func (a *Analysis) MediaAnomalies() []AnomalyError {
	if a == nil || a.Media == nil {
		return nil
	}
	out := append([]AnomalyError(nil), a.Media.Anomalies...)
	SortAnomalies(out)
	return out
}

// AllAnomalies returns both parts' anomalies in canonical order.
func (a *Analysis) AllAnomalies() []AnomalyError {
	if a == nil {
		return nil
	}
	out := append([]AnomalyError(nil), a.MediaAnomalies()...)
	out = append(out, a.RTPAnomalies...)
	SortAnomalies(out)
	return out
}

// Damaged reports whether either input produced any anomaly.
func (a *Analysis) Damaged() bool { return len(a.AllAnomalies()) > 0 }

// assignStructuralIntervals gives time-free structural anomalies (bad headers,
// truncated tails) the span of the cluster they belong to. A damaged element
// inside a cluster maps to that cluster; damage past the final cluster maps to
// the final cluster, because truncation necessarily affects the tail. Entries
// therefore always reference a real media interval instead of [0,0).
func assignStructuralIntervals(res *ParseResult) {
	if res == nil || len(res.Clusters) == 0 {
		return
	}
	clusters := append([]ClusterInfo(nil), res.Clusters...)
	sort.SliceStable(clusters, func(i, j int) bool { return clusters[i].Offset < clusters[j].Offset })
	spanAt := func(off int64) Interval {
		var chosen *ClusterInfo
		for i := range clusters {
			if off >= clusters[i].Offset {
				chosen = &clusters[i]
			}
		}
		if chosen == nil {
			chosen = &clusters[0]
		}
		return Interval{Start: chosen.StartNs, End: chosen.EndNs}
	}
	for i := range res.Anomalies {
		a := &res.Anomalies[i]
		if !a.Interval.Empty() || a.Offset < 0 {
			continue
		}
		a.Interval = spanAt(a.Offset)
	}
}
