// Package manifest records everything a committed run claims, so an
// independent verify pass can recheck digests, repair mapping, sample counts,
// duration and bitrate.
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"avpipe/internal/config"
	"avpipe/internal/model"
	"avpipe/internal/repair"
	"avpipe/internal/scan"
)

// Record is one committed sample: its stable input key, repaired position and
// output content hash.
type Record struct {
	Key         string `json:"key"`
	Track       int    `json:"track"`
	Sample      int    `json:"sample"`
	CorrectedNS int64  `json:"corrected_ns"`
	OffsetNS    int64  `json:"offset_ns"`
	EndNS       int64  `json:"end_ns"`
	Bytes       int    `json:"bytes"`
	Hash        string `json:"hash"`
}

// Correction mirrors a repair correction for auditability.
type Correction struct {
	Track       int    `json:"track"`
	Sample      int    `json:"sample"`
	Kind        string `json:"kind"`
	RawNS       int64  `json:"raw_ns"`
	CorrectedNS int64  `json:"corrected_ns"`
	OffsetNS    int64  `json:"offset_ns"`
	InputOffset int64  `json:"input_offset"`
	Recoverable bool   `json:"recoverable"`
	StopTrack   bool   `json:"stop_track,omitempty"`
}

// TrackStats summarises delivery per track.
type TrackStats struct {
	ID        int    `json:"id"`
	Planned   int    `json:"planned"`
	Delivered int    `json:"delivered"`
	Truncated int    `json:"truncated"`
	Stopped   bool   `json:"stopped"`
	StoppedAt int    `json:"stopped_at,omitempty"`
	StopCode  string `json:"stop_code,omitempty"`
}

// Limits are the constraints the run was launched with.
type Limits struct {
	TargetCoverage float64 `json:"target_coverage"`
	MaxKbps        int     `json:"max_kbps"`
	BudgetMS       int     `json:"budget_ms"`
}

// Stats are the aggregate checks.
type Stats struct {
	Samples       int   `json:"samples"`
	DurationNS    int64 `json:"duration_ns"`
	Bytes         int64 `json:"bytes"`
	Kbps          int   `json:"kbps"`
	Boundaries    int   `json:"boundaries"`
	Repairable    int   `json:"repairable"`
	StoppedTracks int   `json:"stopped_tracks"`
}

// Manifest is the committed description of a run.
type Manifest struct {
	Version      int            `json:"version"`
	InputDigest  string         `json:"input_digest"`
	PlanDigest   string         `json:"plan_digest"`
	ConfigDigest string         `json:"config_digest"`
	Limits       Limits         `json:"limits"`
	Config       ConfigSnapshot `json:"config"`
	Tracks       []TrackStats   `json:"tracks"`
	Corrections  []Correction   `json:"corrections"`
	Stats        Stats          `json:"stats"`
	Records      []Record       `json:"records"`
	OutputHash   string         `json:"output_hash"`
	Issues       []model.Issue  `json:"issues,omitempty"`
	// DroppedSamples counts planned samples the run could not deliver.
	DroppedSamples int `json:"dropped_samples"`
}

// ConfigSnapshot is the subset of the derived config bound into a manifest.
type ConfigSnapshot struct {
	Coverage    float64      `json:"coverage"`
	Kbps        int          `json:"kbps"`
	Allocations []Allocation `json:"allocations,omitempty"`
}

// Allocation is a manifest copy of the per-track bitrate split.
type Allocation struct {
	Track int `json:"track"`
	Kbps  int `json:"kbps"`
}

// OutputDir returns the default per-input output directory.
func OutputDir(inputDir string) string { return filepath.Join(inputDir, "out") }

// Path returns the manifest path inside an output directory.
func Path(outDir string) string { return filepath.Join(outDir, "manifest.json") }

// Build assembles a manifest from the run's inputs. It is deterministic for a
// given input tree and limits: no timings are recorded.
func Build(idx *scan.Index, rep *repair.Report, cfg *config.Config, lim config.Limits) (*Manifest, error) {
	m := &Manifest{
		Version:      1,
		InputDigest:  idx.Digest,
		PlanDigest:   idx.PlanDigest,
		ConfigDigest: cfg.Digest(),
		Limits:       Limits{TargetCoverage: lim.TargetCoverage, MaxKbps: lim.MaxKbps, BudgetMS: lim.BudgetMS},
		Config:       ConfigSnapshot{Coverage: cfg.Coverage, Kbps: cfg.Kbps},
		Stats: Stats{
			Boundaries: idx.Boundaries(),
			Repairable: rep.Repairable,
		},
	}
	for _, a := range cfg.Allocations {
		m.Config.Allocations = append(m.Config.Allocations, Allocation{Track: a.Track, Kbps: a.Kbps})
	}
	for i := range rep.Tracks {
		tr := &rep.Tracks[i]
		planned := 0
		if pt := findPlanTrack(idx, tr.ID); pt != nil {
			planned = pt.TrackSamples()
		}
		st := TrackStats{ID: tr.ID, Planned: planned, Delivered: len(tr.Samples), Truncated: tr.Truncated, Stopped: tr.Stopped, StoppedAt: tr.StoppedAt}
		if planned > len(tr.Samples) {
			m.DroppedSamples += planned - len(tr.Samples)
		}
		if tr.StopIssue != nil {
			st.StopCode = string(tr.StopIssue.Code)
		}
		if st.Stopped {
			m.Stats.StoppedTracks++
		}
		m.Tracks = append(m.Tracks, st)
		for _, c := range tr.Corrections {
			m.Corrections = append(m.Corrections, Correction{
				Track: c.Track, Sample: c.Sample, Kind: string(c.Kind), RawNS: c.RawNS,
				CorrectedNS: c.CorrectedNS, OffsetNS: c.OffsetNS, InputOffset: c.InputOffset,
				Recoverable: c.Recoverable, StopTrack: c.StopTrack,
			})
		}
		for _, s := range tr.Samples {
			rec := Record{
				Key: s.Sample.Key.String(), Track: s.Sample.Track, Sample: s.Sample.Index,
				CorrectedNS: s.CorrectedNS, OffsetNS: s.OffsetNS, EndNS: s.EndNS(), Bytes: s.Sample.Size,
			}
			body := sampleBody(s)
			sum := sha256.Sum256(body)
			rec.Hash = hex.EncodeToString(sum[:])
			m.Records = append(m.Records, rec)
			m.Stats.Samples++
			m.Stats.Bytes += int64(s.Sample.Size)
			if s.EndNS() > m.Stats.DurationNS {
				m.Stats.DurationNS = s.EndNS()
			}
		}
		for _, issue := range tr.Issues {
			m.Issues = append(m.Issues, issue)
		}
	}
	sort.SliceStable(m.Records, func(i, j int) bool {
		a, b := m.Records[i], m.Records[j]
		if a.CorrectedNS != b.CorrectedNS {
			return a.CorrectedNS < b.CorrectedNS
		}
		if a.Track != b.Track {
			return a.Track < b.Track
		}
		return a.Sample < b.Sample
	})
	sort.SliceStable(m.Corrections, func(i, j int) bool {
		a, b := m.Corrections[i], m.Corrections[j]
		if a.Track != b.Track {
			return a.Track < b.Track
		}
		return a.Sample < b.Sample
	})
	if m.Stats.DurationNS > 0 {
		m.Stats.Kbps = int((float64(m.Stats.Bytes) * 8 / (float64(m.Stats.DurationNS) / float64(model.NanoPerSecond))) / 1000)
	}
	m.OutputHash = aggregateHash(m.Records)
	return m, nil
}

func findPlanTrack(idx *scan.Index, id int) *model.PlanTrack {
	for i := range idx.Plan.Tracks {
		if idx.Plan.Tracks[i].ID == id {
			return &idx.Plan.Tracks[i]
		}
	}
	return nil
}

func sampleBody(s repair.SampleTime) []byte {
	return []byte(fmt.Sprintf("%s %d %d %d %d\n", s.Sample.Key.String(), s.CorrectedNS, s.OffsetNS, s.Sample.Size, s.EndNS()))
}

// Marshal renders the manifest deterministically.
func (m *Manifest) Marshal() ([]byte, error) {
	blob, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("manifest: marshal: %w", err)
	}
	return append(blob, '\n'), nil
}

func aggregateHash(records []Record) string {
	h := sha256.New()
	for _, r := range records {
		fmt.Fprintf(h, "%s:%s\n", r.Key, r.Hash)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Write persists the manifest atomically.
func (m *Manifest) Write(outDir string) error {
	blob, err := m.Marshal()
	if err != nil {
		return err
	}
	tmp := Path(outDir) + ".tmp"
	if err := os.WriteFile(tmp, blob, 0o644); err != nil {
		return fmt.Errorf("manifest: write: %w", err)
	}
	if err := os.Rename(tmp, Path(outDir)); err != nil {
		return fmt.Errorf("manifest: commit: %w", err)
	}
	return nil
}

// Load reads a manifest.
func Load(outDir string) (*Manifest, []byte, error) {
	blob, err := os.ReadFile(Path(outDir))
	if err != nil {
		return nil, nil, fmt.Errorf("manifest: read: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(blob, &m); err != nil {
		return nil, nil, fmt.Errorf("manifest: parse: %w", err)
	}
	return &m, blob, nil
}

// Diff counts top-level fields that differ between two marshalled manifests.
func Diff(oldBlob, newBlob []byte) int {
	var a, b map[string]json.RawMessage
	if len(oldBlob) == 0 {
		if len(newBlob) == 0 {
			return 0
		}
		return 1
	}
	if json.Unmarshal(oldBlob, &a) != nil || json.Unmarshal(newBlob, &b) != nil {
		return 1
	}
	diff := 0
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	for k := range keys {
		if string(a[k]) != string(b[k]) {
			diff++
		}
	}
	return diff
}
