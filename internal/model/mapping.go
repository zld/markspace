package model

import (
	"encoding/json"
	"os"
)

// MappingRule is one explicit source-track -> target-track rule.
type MappingRule struct {
	SourceTrackID uint32 `json:"source_track_id"`
	TargetTrackID uint32 `json:"target_track_id"`
	MediaType     string `json:"media_type"`
	Codec         string `json:"codec"`
}

// MappingSpec is the validated mapping document.
type MappingSpec struct {
	TargetTimescale uint32        `json:"target_timescale"`
	Rules           []MappingRule `json:"rules"`
}

// MappedTrack binds a source track to its rule after validation.
type MappedTrack struct {
	Rule  MappingRule
	Track *Track
}

// LoadMapping reads and parses a mapping JSON document.
func LoadMapping(path string) (*MappingSpec, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, NewFault(CodeIO, StageMapping, 0, "read mapping: %v", err)
	}
	var spec MappingSpec
	if err := json.Unmarshal(b, &spec); err != nil {
		return nil, NewFault(CodeBadBox, StageMapping, 0, "invalid mapping json: %v", err)
	}
	return &spec, nil
}

// ValidateMapping checks every rule against the demuxed tracks. It fails the
// whole asset on:
//   - a rule whose source track does not exist (CodeMissingTrack),
//   - a duplicated target track id (CodeDuplicateTarget),
//   - a media-type or codec mismatch (CodeUnsupportedCodec),
//   - a zero target timescale or integer rescale overflow
//     (CodeTimescaleOverflow).
//
// On success it returns the source tracks in rule order.
func ValidateMapping(spec *MappingSpec, tracks []*Track) ([]MappedTrack, error) {
	if spec.TargetTimescale == 0 {
		return nil, NewFault(CodeTimescaleOverflow, StageMapping, 0,
			"mapping target_timescale must be non-zero")
	}
	byID := make(map[uint32]*Track, len(tracks))
	for _, t := range tracks {
		byID[t.TrackID] = t
	}
	seenTargets := make(map[uint32]bool, len(spec.Rules))
	out := make([]MappedTrack, 0, len(spec.Rules))
	for _, rule := range spec.Rules {
		t, ok := byID[rule.SourceTrackID]
		if !ok {
			return nil, NewFault(CodeMissingTrack, StageMapping, 0,
				"rule references unknown source track %d", rule.SourceTrackID)
		}
		if seenTargets[rule.TargetTrackID] {
			return nil, NewFault(CodeDuplicateTarget, StageMapping, 0,
				"target track %d mapped more than once", rule.TargetTrackID)
		}
		seenTargets[rule.TargetTrackID] = true
		if rule.MediaType != "" && rule.MediaType != t.MediaType {
			return nil, NewFault(CodeUnsupportedCodec, StageMapping, 0,
				"track %d media type mismatch: rule=%q actual=%q",
				rule.SourceTrackID, rule.MediaType, t.MediaType).WithTrack(t.TrackID)
		}
		if rule.Codec != "" && rule.Codec != t.Codec.Codec {
			return nil, NewFault(CodeUnsupportedCodec, StageMapping, 0,
				"track %d codec mismatch: rule=%q actual=%q",
				rule.SourceTrackID, rule.Codec, t.Codec.Codec).WithTrack(t.TrackID)
		}
		// Prove the timebase conversion is representable for the largest DTS
		// and every duration before any bytes are written.
		last := len(t.Samples) - 1
		if last >= 0 {
			if _, err := Rescale(t.Samples[last].DTS, t.Timescale, spec.TargetTimescale); err != nil {
				return nil, AsFault(err).WithTrack(t.TrackID)
			}
			for _, s := range t.Samples {
				if _, err := RescaleDuration(s.Duration, t.Timescale, spec.TargetTimescale); err != nil {
					return nil, AsFault(err).WithTrack(t.TrackID)
				}
				if _, err := Rescale(s.PTSOffset, t.Timescale, spec.TargetTimescale); err != nil {
					return nil, AsFault(err).WithTrack(t.TrackID)
				}
			}
		}
		out = append(out, MappedTrack{Rule: rule, Track: t})
	}
	return out, nil
}
