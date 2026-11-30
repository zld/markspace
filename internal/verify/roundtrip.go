// Package verify recomputes manifest facts from the input and reports the
// acceptance metrics: roundtrip rate, keyframe hit rate, per-segment hash
// agreement, alignment error and recovered fragment count.
package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"avcheck/internal/fault"
	"avcheck/internal/fragment"
	"avcheck/internal/manifest"
)

// GroupReport is the verification of one input group.
type GroupReport struct {
	Group              string   `json:"group"`
	RoundtripRate      float64  `json:"roundtrip_rate"`
	KeyframeHitRate    float64  `json:"keyframe_hit_rate"`
	SegmentSHA256Match float64  `json:"segment_sha256_match"`
	AlignmentMaxTicks  int      `json:"alignment_max_ticks"`
	RecoveredFragments int      `json:"recovered_fragments"`
	ExpectedFragments  int      `json:"expected_fragments,omitempty"`
	ManifestStable     bool     `json:"manifest_stable"`
	CorruptFragments   int      `json:"corrupt_fragments"`
	Failures           []string `json:"failures,omitempty"`
}

// Report is the aggregate verification outcome.
type Report struct {
	Groups             []GroupReport `json:"groups"`
	RoundtripRate      float64       `json:"roundtrip_rate"`
	KeyframeHitRate    float64       `json:"keyframe_hit_rate"`
	SegmentSHA256Match float64       `json:"segment_sha256_match"`
	AlignmentMaxTicks  int           `json:"alignment_max_ticks"`
	RecoveredFragments int           `json:"recovered_fragments"`
	OK                 bool          `json:"ok"`
	Failures           []string      `json:"failures,omitempty"`
}

// Expected maps a representation name to the fragment count its generator
// reported as recovered.
type Expected map[string]int

// ReadExpected loads the generator's report.json so recovered fragments can
// be compared with what was planted.
func ReadExpected(inputDir string) (Expected, error) {
	data, err := os.ReadFile(filepath.Join(inputDir, "report.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fault.Wrap(fault.StageVerify, fault.ReasonIO, 0, err)
	}
	var raw struct {
		Representations []struct {
			Name               string `json:"name"`
			RecoveredFragments int    `json:"recovered_fragments"`
		} `json:"representations"`
		Corrupt []struct {
			Name               string `json:"name"`
			RecoveredFragments int    `json:"recovered_fragments"`
		} `json:"corrupt"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fault.Wrap(fault.StageVerify, fault.ReasonIO, 0, err)
	}
	out := Expected{}
	for _, r := range raw.Representations {
		if r.RecoveredFragments > 0 {
			out[r.Name] = r.RecoveredFragments
		}
	}
	for _, r := range raw.Corrupt {
		if r.RecoveredFragments > 0 {
			out[r.Name] = r.RecoveredFragments
		}
	}
	return out, nil
}

// Run verifies every group manifest against its inputs.
func Run(groups []Group, exp Expected) (Report, error) {
	var out Report
	if len(groups) == 0 {
		return out, fault.New(fault.StageVerify, fault.ReasonUnrecoverable, -1, "nothing to verify")
	}
	for _, g := range groups {
		gr, err := verifyGroup(g, g.Manifest.Group, exp)
		if err != nil {
			return out, err
		}
		out.Groups = append(out.Groups, gr)
		out.RoundtripRate = worst(out.RoundtripRate, gr.RoundtripRate)
		out.KeyframeHitRate = worst(out.KeyframeHitRate, gr.KeyframeHitRate)
		out.SegmentSHA256Match = worst(out.SegmentSHA256Match, gr.SegmentSHA256Match)
		if gr.AlignmentMaxTicks > out.AlignmentMaxTicks {
			out.AlignmentMaxTicks = gr.AlignmentMaxTicks
		}
		if gr.RecoveredFragments > out.RecoveredFragments {
			out.RecoveredFragments = gr.RecoveredFragments
		}
		out.Failures = append(out.Failures, gr.Failures...)
	}
	// RTP anchors are evidence, not a hard failure: a mismatch means the
	// fMP4 time mapping and the RTP clock disagree, which is worth surfacing
	// in the report but should not rewrite media times.
	out.OK = len(out.Failures) == 0
	return out, nil
}

// worst returns the lower of two rates, using the first non-zero value as
// the baseline so the aggregate reflects the weakest group.
func worst(acc, v float64) float64 {
	if acc == 0 {
		return v
	}
	if v < acc || acc == 0 {
		return v
	}
	return acc
}

// verifyGroup checks one manifest.
func verifyGroup(g Group, groupName string, exp Expected) (GroupReport, error) {
	rep := GroupReport{Group: groupName}
	byName := map[string]manifest.Input{}
	for _, in := range g.Inputs {
		byName[in.Name] = in
	}

	var totalSamples, roundtripOK int
	var hitTotal, hitOK int
	recovered := map[string]int{}
	for _, r := range g.Manifest.Representations {
		in, ok := byName[r.Name]
		if !ok {
			rep.Failures = append(rep.Failures, "representation missing from inputs: "+r.Name)
			continue
		}
		second, err := fragment.Parse(in.Data)
		if err != nil {
			rep.Failures = append(rep.Failures, "reparse failed for "+r.Name)
			continue
		}
		ix, err := fragment.BuildIndex(second)
		if err != nil {
			return rep, err
		}
		recovered[r.Name] = countRecoveredFragments(g.Manifest, r.Name)
		tr := second.Init.Track(r.VideoTrackID)
		if tr == nil {
			rep.Failures = append(rep.Failures, "missing video track for "+r.Name)
			continue
		}
		for _, run := range ix.Runs {
			if run.TrackID != r.VideoTrackID {
				continue
			}
			for _, s := range run.Samples {
				totalSamples++
				ns, err := tr.Timeline.ToNanos(int64(s.DecodeTicks), -1)
				if err == nil && ns == s.DecodeNS {
					roundtripOK++
				}
			}
		}
		listed := map[int64]bool{}
		for _, kf := range r.Keyframes {
			listed[kf.TimeNS] = true
		}
		for _, kf := range ix.Keyframes(r.VideoTrackID) {
			hitTotal++
			if listed[kf.TimeNS] {
				hitOK++
			}
		}
	}
	if totalSamples > 0 {
		rep.RoundtripRate = float64(roundtripOK) / float64(totalSamples)
	} else {
		rep.RoundtripRate = 1
	}
	if hitTotal > 0 {
		rep.KeyframeHitRate = float64(hitOK) / float64(hitTotal)
	} else {
		rep.KeyframeHitRate = 1
	}

	var hashTotal, hashOK int
	for _, seg := range g.Manifest.Segments {
		for name, want := range seg.Hashes {
			in, ok := byName[name]
			br, hasRange := seg.ByteRanges[name]
			hashTotal++
			if !ok || !hasRange || br.Start < 0 || br.End > int64(len(in.Data)) || br.End < br.Start {
				continue
			}
			sum := sha256.Sum256(in.Data[br.Start:br.End])
			if hex.EncodeToString(sum[:]) == want {
				hashOK++
			}
		}
	}
	if hashTotal > 0 {
		rep.SegmentSHA256Match = float64(hashOK) / float64(hashTotal)
	} else {
		rep.SegmentSHA256Match = 1
	}

	rebuilt, err := manifest.Build(g.Inputs)
	if err != nil {
		rep.Failures = append(rep.Failures, "rebuild failed: "+err.Error())
	} else {
		rebuilt.Group = g.Manifest.Group
		a, errA := g.Manifest.Marshal()
		b, errB := rebuilt.Marshal()
		rep.ManifestStable = errA == nil && errB == nil && string(a) == string(b)
		if !rep.ManifestStable {
			rep.Failures = append(rep.Failures, "manifest is not stable across rebuilds")
		}
	}

	rep.AlignmentMaxTicks = g.Manifest.Alignment.MaxErrorTicks
	rep.CorruptFragments = g.Manifest.CorruptFragments
	// Compare each representation against the generator's own claim.
	for name, n := range recovered {
		if want, ok := exp[name]; ok && want != 0 {
			rep.ExpectedFragments += want
			if want != n {
				rep.Failures = append(rep.Failures, "recovered fragments differ from generator report for "+name)
			}
		}
		rep.RecoveredFragments += n
	}
	if !rep.ManifestStable {
		// Already recorded above.
	}
	if rep.AlignmentMaxTicks > 1 {
		rep.Failures = append(rep.Failures, "alignment error exceeds one tick")
	}
	if rep.RoundtripRate < 1 {
		rep.Failures = append(rep.Failures, "roundtrip rate below 100%")
	}
	if rep.KeyframeHitRate < 1 {
		rep.Failures = append(rep.Failures, "keyframe hit rate below 100%")
	}
	if rep.SegmentSHA256Match < 1 {
		rep.Failures = append(rep.Failures, "segment hash match below 100%")
	}
	return rep, nil
}

// countRecoveredFragments counts distinct fragment indexes that appear in a
// representation's segment hashes; isolated fragments leave no hash.
func countRecoveredFragments(m *manifest.Manifest, repName string) int {
	seen := map[int]bool{}
	for _, seg := range m.Segments {
		for _, fh := range seg.FragmentHash[repName] {
			seen[fh.Index] = true
		}
	}
	return len(seen)
}

// Group is one manifest plus the inputs it was built from.
type Group struct {
	Manifest *manifest.Manifest
	Inputs   []manifest.Input
}

// GroupNameOf returns the file stem of an input path.
func GroupNameOf(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
}
