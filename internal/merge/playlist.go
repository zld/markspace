// Package merge renders deterministic output playlists from validated
// manifest models. Rendering is a pure function of stable keys: rows are
// sorted by representation id and segment index, serialized in one fixed
// textual form and hashed, so two runs over identical inputs always produce
// the same bytes and the same manifest digest.
package merge

import (
	"fmt"
	"sort"
	"strings"

	"mediad/internal/index"
	"mediad/internal/manifest"
)

// PlaylistEntry is one output row keyed for stable ordering.
type PlaylistEntry struct {
	StableKey      string
	Representation string
	SegmentIndex   int
	URI            string
	StartNanos     int64
	DurationNanos  int64
	Discontinuity  bool
}

// BuildEntries converts a parsed playlist into stable, sorted entries.
func BuildEntries(pl *manifest.Playlist) []PlaylistEntry {
	reps := append([]*manifest.Representation(nil), pl.Representations...)
	sort.Slice(reps, func(i, j int) bool { return reps[i].ID < reps[j].ID })
	var out []PlaylistEntry
	for _, rep := range reps {
		segs := append([]*manifest.Segment(nil), rep.Segments...)
		sort.Slice(segs, func(i, j int) bool { return segs[i].Index < segs[j].Index })
		for _, seg := range segs {
			out = append(out, PlaylistEntry{
				StableKey:      fmt.Sprintf("%s/%010d", rep.ID, seg.Index),
				Representation: rep.ID,
				SegmentIndex:   seg.Index,
				URI:            seg.URI,
				StartNanos:     seg.StartNanos,
				DurationNanos:  seg.DurationNanos,
				Discontinuity:  seg.Discontinuity,
			})
		}
	}
	return out
}

// Render serializes entries into the canonical playlist text. The format is
// fixed (no timestamps, no map iteration, LF newlines) so the output bytes
// are reproducible across processes and machines.
func Render(kind string, entries []PlaylistEntry) []byte {
	sorted := append([]PlaylistEntry(nil), entries...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Representation != sorted[j].Representation {
			return sorted[i].Representation < sorted[j].Representation
		}
		return sorted[i].SegmentIndex < sorted[j].SegmentIndex
	})
	var b strings.Builder
	fmt.Fprintf(&b, "# mediad merged playlist kind=%s entries=%d\n", kind, len(sorted))
	for _, e := range sorted {
		disc := 0
		if e.Discontinuity {
			disc = 1
		}
		fmt.Fprintf(&b, "%s\trep=%s\tseq=%d\tstart_ns=%d\tdur_ns=%d\tdisc=%d\turi=%s\n",
			e.StableKey, e.Representation, e.SegmentIndex,
			e.StartNanos, e.DurationNanos, disc, e.URI)
	}
	return []byte(b.String())
}

// Digest renders and hashes the playlist in one step, returning the bytes
// alongside the SHA-256 digest.
func Digest(kind string, entries []PlaylistEntry) ([]byte, index.Digest) {
	data := Render(kind, entries)
	return data, index.SHA256Bytes(data)
}
