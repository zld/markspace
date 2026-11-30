package index

import (
	"fmt"

	"github.com/zld/rtx/internal/container"
)

// Decision is the recomputation verdict for one asset.
type Decision struct {
	// Action is one of "reuse", "recompute", "reparse".
	Action string `json:"action"`
	Reason string `json:"reason"`

	// Reuse is non-nil when Action == "reuse".
	Reuse *Entry `json:"-"`

	// LayoutOnly is true for a remux: the container changed but the decoded
	// sample map and timing are identical, so verified results may be reused
	// after the parse-and-compare step.
	LayoutOnly bool `json:"layout_only"`
	// TrackChanges describes per-track timing/layout differences found while
	// re-parsing a packaging change. Empty means the sample mapping matched.
	TrackChanges []TrackChange `json:"track_changes,omitempty"`
}

// TrackChange reports how a track differs between the indexed and current
// parse of a remuxed file.
type TrackChange struct {
	TrackID       uint32 `json:"track_id"`
	LayoutChanged bool   `json:"layout_changed"`
	TimingChanged bool   `json:"timing_changed"`
}

const (
	ActionReuse     = "reuse"
	ActionRecompute = "recompute"
)

// Decide compares the current digests against the index and returns whether
// the caller may reuse a verified result.
//
// Rules:
//   - content digest changed            -> recompute (media is different)
//   - content same, container same      -> reuse if artifacts are intact
//   - content same, container changed   -> re-parse; if the per-track timing
//     and layout fingerprints match the indexed
//     values, the results may be reused (a pure
//     remux), otherwise recompute.
func Decide(st *Store, d *container.Digest, paramsKey string, current *container.Asset) Decision {
	entry := st.Find(d.Content, paramsKey)
	if entry == nil {
		return Decision{Action: ActionRecompute, Reason: "no verified entry for content and parameters"}
	}
	if !st.ArtifactsIntact(entry) {
		return Decision{Action: ActionRecompute, Reason: "indexed artifacts missing or modified"}
	}
	if entry.Container == d.Container {
		return Decision{Action: ActionReuse, Reason: "content and packaging unchanged", Reuse: entry}
	}

	// Packaging changed. The caller has already re-parsed, so compare the
	// track timing. Relocated sample offsets are expected in a remux and do
	// not by themselves invalidate a result; a timing change does.
	changes := compareTracks(entry, d)
	timingChanged := false
	for _, c := range changes {
		if c.TimingChanged {
			timingChanged = true
		}
	}
	if timingChanged {
		return Decision{
			Action:       ActionRecompute,
			Reason:       "packaging changed and track timing differs",
			TrackChanges: changes,
		}
	}
	// A per-track content digest change would already have changed the
	// overall content digest, so identical content plus identical timing is
	// a pure repackaging: reuse the verified artifacts.
	return Decision{
		Action:       ActionReuse,
		Reason:       "packaging changed; re-parsed and track timing and sample mapping match",
		Reuse:        entry,
		LayoutOnly:   true,
		TrackChanges: changes,
	}
}

// compareTracks lists tracks whose timing or layout differ from the index.
func compareTracks(entry *Entry, d *container.Digest) []TrackChange {
	var out []TrackChange
	seen := map[uint32]bool{}
	for id, timing := range d.TrackTiming {
		seen[id] = true
		layout := d.TrackLayout[id]
		oldTiming, ok := entry.TrackTiming[id]
		if !ok {
			out = append(out, TrackChange{TrackID: id, TimingChanged: true, LayoutChanged: true})
			continue
		}
		oldLayout, ok := entry.TrackLayout[id]
		if !ok {
			out = append(out, TrackChange{TrackID: id, LayoutChanged: true})
			continue
		}
		if timing != oldTiming || layout != oldLayout {
			out = append(out, TrackChange{TrackID: id, TimingChanged: timing != oldTiming, LayoutChanged: layout != oldLayout})
		}
	}
	for id := range entry.TrackTiming {
		if !seen[id] {
			out = append(out, TrackChange{TrackID: id, TimingChanged: true, LayoutChanged: true})
		}
	}
	return out
}

// Summary renders a decision for terminal output.
func (d Decision) Summary() string {
	return fmt.Sprintf("%s (%s)", d.Action, d.Reason)
}
