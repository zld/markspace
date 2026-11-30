package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	"continuity/internal/fault"
)

// commitOutput stages the per-asset output in a sibling temp file and
// renames it into place, so an interrupted transform never leaves a
// half-written committed output.
func commitOutput(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fault.New(fault.KindCheckpoint, path, -1, "pipeline", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fault.New(fault.KindCheckpoint, path, -1, "pipeline", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fault.New(fault.KindCheckpoint, path, -1, "pipeline", err)
	}
	return nil
}

func decodeOutcome(b []byte) AssetOutcome {
	var o AssetOutcome
	if err := json.Unmarshal(b, &o); err != nil {
		return AssetOutcome{}
	}
	return o
}

func tally(assets []AssetOutcome) (recomputed, reused int) {
	for _, a := range assets {
		if a.Reused {
			reused++
		} else {
			recomputed++
		}
	}
	return
}

func errorStrings(errs []error) []string {
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		out = append(out, e.Error())
	}
	sort.Strings(out)
	return out
}

// asFault unwraps to a *fault.Error, mirroring errors.As without the
// import cycle of a target interface declaration at each call site.
func asFault(err error, target **fault.Error) bool {
	for err != nil {
		if fe, ok := err.(*fault.Error); ok {
			*target = fe
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// stableAsset is the run-independent subset of AssetOutcome that feeds the
// run-level SHA-256. Recomputed/reused flags and other ephemeral fields are
// deliberately excluded.
type stableAsset struct {
	Path        string  `json:"path"`
	Sequence    uint32  `json:"sequence"`
	BaseMediaTS uint64  `json:"base_media_time"`
	Timescale   uint32  `json:"timescale"`
	SampleCount int     `json:"sample_count"`
	VFR         bool    `json:"vfr"`
	PayloadHash string  `json:"payload_hash"`
	StructHash  string  `json:"structure_hash"`
	StartMs     float64 `json:"start_ms"`
	DurationMs  float64 `json:"duration_ms"`
}

// hashReport hashes the stable per-asset outcomes so identical asset
// processing always yields the same SHA-256, including across resumes and
// first-run versus repeat-run executions.
func hashReport(r *Report) string {
	stable := struct {
		Assets []stableAsset `json:"assets"`
	}{Assets: make([]stableAsset, 0, len(r.Assets))}
	for _, a := range r.Assets {
		stable.Assets = append(stable.Assets, stableAsset{
			Path: a.Path, Sequence: a.Sequence, BaseMediaTS: a.BaseMediaTS,
			Timescale: a.Timescale, SampleCount: a.SampleCount, VFR: a.VFR,
			PayloadHash: a.PayloadHash, StructHash: a.StructHash,
			StartMs: a.StartMs, DurationMs: a.DurationMs,
		})
	}
	b, _ := json.Marshal(stable)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
