// Package pipeline wires the media subsystems into the acceptance cases. It
// validates a manifest, demuxes declared sources, plans track mappings, remuxes
// losslessly and verifies the result, all as an idempotent task DAG.
package pipeline

import (
	"encoding/json"
	"fmt"
	"sort"

	"mediacross/internal/demux"
	"mediacross/internal/report"
)

// Manifest is the declarative description of one distribution job.
type Manifest struct {
	Case string `json:"case"`
	// Sources declares each input's id, container format and origin node. The
	// format is verified against the file, never inferred from its name.
	Sources []SourceDecl `json:"sources"`
	// Tracks declares every source track that may be used and its output
	// target. A track that is not declared here is refused.
	Tracks []TrackDecl `json:"tracks"`
	// Switches declares explicit source changes for multi-source targets.
	Switches []SwitchDecl `json:"switches,omitempty"`
}

// SourceDecl is one declared input.
type SourceDecl struct {
	ID     string `json:"id"`
	Format string `json:"format"`
	Node   string `json:"node"`
}

// TrackDecl maps a declared source track to an output track.
type TrackDecl struct {
	Source   string `json:"source"`
	TrackID  uint32 `json:"track_id"`
	TargetID uint32 `json:"target_id"`
	Kind     string `json:"kind"`
	// Codec is the encoding the manifest asserts. A mismatch with the container
	// is rejected: undeclared or unsupported encodings never reach the muxer.
	Codec string `json:"codec,omitempty"`
	// Order positions this declaration in the target's source sequence. Ties are
	// resolved by source id, never by track order in the file.
	Order int `json:"order,omitempty"`
}

// SwitchDecl is an explicit boundary marker between two sources of a target.
type SwitchDecl struct {
	Target  uint32 `json:"target"`
	Source  string `json:"source"`
	TrackID uint32 `json:"track_id"`
	// Continue asks for gapless continuation at the previous timeline position.
	Continue bool `json:"continue"`
}

// ParseManifest decodes and validates a manifest.
func ParseManifest(data []byte) (*Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(newByteReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, report.New(report.StageManifest, report.ClassManifestInvalid,
			"cannot parse manifest: %v", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks the manifest is internally consistent and within the
// supported format set. It does not touch any input.
func (m *Manifest) Validate() error {
	if len(m.Sources) == 0 {
		return report.New(report.StageManifest, report.ClassManifestInvalid,
			"manifest declares no sources")
	}
	sourceByID := map[string]SourceDecl{}
	for _, s := range m.Sources {
		if s.ID == "" {
			return report.New(report.StageManifest, report.ClassManifestInvalid,
				"source with empty id").WithSource(s.ID)
		}
		if _, dup := sourceByID[s.ID]; dup {
			return report.New(report.StageManifest, report.ClassManifestInvalid,
				"duplicate source id %q", s.ID).WithSource(s.ID)
		}
		if _, err := demux.ParseFormat(s.Format); err != nil {
			return report.AsFault(err).WithSource(s.ID).WithDetail("node=%s", s.Node)
		}
		sourceByID[s.ID] = s
	}
	if len(m.Tracks) == 0 {
		return report.New(report.StageManifest, report.ClassManifestInvalid,
			"manifest maps no tracks")
	}
	seenTarget := map[uint32]bool{}
	for _, t := range m.Tracks {
		if _, ok := sourceByID[t.Source]; !ok {
			return report.New(report.StageManifest, report.ClassManifestInvalid,
				"track mapping references undeclared source %q", t.Source).WithSource(t.Source).
				WithTrack(t.TrackID)
		}
		if t.TrackID == 0 {
			return report.New(report.StageManifest, report.ClassManifestInvalid,
				"track id 0 is invalid").WithSource(t.Source)
		}
		if t.TargetID == 0 {
			return report.New(report.StageManifest, report.ClassManifestInvalid,
				"target id 0 is invalid").WithSource(t.Source).WithTrack(t.TrackID)
		}
		if t.Kind != "" && t.Kind != string(demux.KindVideo) && t.Kind != string(demux.KindAudio) {
			return report.New(report.StageManifest, report.ClassManifestInvalid,
				"target kind %q is not audio or video", t.Kind).WithSource(t.Source).WithTrack(t.TrackID)
		}
		if t.Codec != "" {
			if _, ok := demux.LookupCodec(t.Codec); !ok {
				// Recorded as an undeclared codec: the manifest asserts an
				// encoding the remux allowlist does not contain.
				return report.New(report.StageManifest, report.ClassUndeclaredCodec,
					"declared codec %q is not in the lossless remux allowlist", t.Codec).
					WithSource(t.Source).WithTrack(t.TrackID)
			}
		}
		seenTarget[t.TargetID] = true
	}
	for _, sw := range m.Switches {
		if !seenTarget[sw.Target] {
			return report.New(report.StageManifest, report.ClassManifestInvalid,
				"switch references undeclared target track %d", sw.Target).WithTrack(sw.Target)
		}
		if _, ok := sourceByID[sw.Source]; !ok {
			return report.New(report.StageManifest, report.ClassManifestInvalid,
				"switch references undeclared source %q", sw.Source).WithSource(sw.Source)
		}
	}
	return nil
}

// Targets groups the track declarations by output track, in a deterministic
// order: first by the declaration's Order, then by source id.
func (m *Manifest) Targets() []uint32 {
	seen := map[uint32]bool{}
	var ids []uint32
	for _, t := range m.Tracks {
		if !seen[t.TargetID] {
			seen[t.TargetID] = true
			ids = append(ids, t.TargetID)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// DeclsFor returns the declarations feeding a target, in source order.
func (m *Manifest) DeclsFor(target uint32) []TrackDecl {
	var out []TrackDecl
	for _, t := range m.Tracks {
		if t.TargetID == target {
			out = append(out, t)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].Source < out[j].Source
	})
	return out
}

// SwitchesFor returns the switch markers for a target and source.
func (m *Manifest) SwitchesFor(target uint32, source string) []SwitchDecl {
	var out []SwitchDecl
	for _, s := range m.Switches {
		if s.Target == target && s.Source == source {
			out = append(out, s)
		}
	}
	return out
}

// summary line helper kept here for stable diagnostics.
func (m *Manifest) String() string {
	return fmt.Sprintf("manifest case=%s sources=%d tracks=%d switches=%d",
		m.Case, len(m.Sources), len(m.Tracks), len(m.Switches))
}
