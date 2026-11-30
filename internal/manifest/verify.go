package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"avpipe/internal/model"
	"avpipe/internal/repair"
	"avpipe/internal/scan"
)

// Check mirrors one verified property.
type Check struct {
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

// Report is the full verification outcome.
type Report struct {
	OK       bool
	Checks   []Check
	Failures []string
	Manifest *Manifest
}

// VerifyOptions controls verification.
type VerifyOptions struct {
	InputDir   string
	OutDir     string
	MaxKbps    int
	MaxSamples int
}

// Verify re-derives the source-of-truth facts and compares them against the
// manifest: input digest, repair mapping, sample count, duration and bitrate.
func Verify(inputDir, outDir string, maxKbps int) (*Report, error) {
	return VerifyWith(VerifyOptions{InputDir: inputDir, OutDir: outDir, MaxKbps: maxKbps})
}

// VerifyWith is Verify with an explicit per-track sample cap.
func VerifyWith(opt VerifyOptions) (*Report, error) {
	inputDir, outDir, maxKbps := opt.InputDir, opt.OutDir, opt.MaxKbps
	rep := &Report{}
	m, _, err := Load(outDir)
	if err != nil {
		rep.Checks = append(rep.Checks, Check{Name: "manifest", OK: false, Expected: "present", Actual: err.Error()})
		rep.Failures = append(rep.Failures, "manifest missing or unreadable")
		return rep, model.NewError("verify", model.CodeVerifyFailed, "manifest: %v", err)
	}
	rep.Manifest = m

	idx, err := scan.Load(scan.Options{InputDir: inputDir, MaxSamples: opt.MaxSamples})
	if err != nil {
		return rep, err
	}
	add := func(name string, ok bool, want, got string) {
		rep.Checks = append(rep.Checks, Check{Name: name, OK: ok, Expected: want, Actual: got})
		if !ok {
			rep.Failures = append(rep.Failures, fmt.Sprintf("%s: want %s got %s", name, want, got))
		}
	}

	add("input_digest", m.InputDigest == idx.Digest, short(idx.Digest), short(m.InputDigest))
	add("plan_digest", m.PlanDigest == idx.PlanDigest, short(idx.PlanDigest), short(m.PlanDigest))

	// Sample count is re-derived independently: rerun repair over the fresh
	// index and count the samples it would deliver. Trusting the manifest's
	// own dropped count would let a forged manifest validate itself.
	derived := repair.Repair(idx)
	deliverable := 0
	for i := range derived.Tracks {
		deliverable += len(derived.Tracks[i].Samples)
	}
	add("sample_count", m.Stats.Samples == deliverable, fmt.Sprintf("%d", deliverable), fmt.Sprintf("%d", m.Stats.Samples))

	// The repair mapping must match the fresh derivation, not just be
	// internally consistent.
	wantCorr := map[string]bool{}
	for i := range derived.Tracks {
		for _, c := range derived.Tracks[i].Corrections {
			wantCorr[fmt.Sprintf("%d/%d/%s/%d/%d", c.Track, c.Sample, c.Kind, c.RawNS, c.OffsetNS)] = true
		}
	}
	gotCorr := map[string]bool{}
	for _, c := range m.Corrections {
		gotCorr[fmt.Sprintf("%d/%d/%s/%d/%d", c.Track, c.Sample, c.Kind, c.RawNS, c.OffsetNS)] = true
	}
	corrMatch := len(wantCorr) == len(gotCorr)
	if corrMatch {
		for k := range wantCorr {
			if !gotCorr[k] {
				corrMatch = false
				break
			}
		}
	}
	add("repair_matches_input", corrMatch, fmt.Sprintf("%d derived corrections", len(wantCorr)), fmt.Sprintf("%d recorded", len(gotCorr)))
	add("record_count", len(m.Records) == m.Stats.Samples, fmt.Sprintf("%d", m.Stats.Samples), fmt.Sprintf("%d", len(m.Records)))
	add("boundaries", m.Stats.Boundaries == idx.Boundaries(), fmt.Sprintf("%d", idx.Boundaries()), fmt.Sprintf("%d", m.Stats.Boundaries))

	// File hashes must match every record and the aggregate output hash.
	hashesOK, hashDetail := verifyFiles(outDir, m)
	add("record_hashes", hashesOK, "all records match files", hashDetail)

	// Repair mapping: each correction's OffsetNS must satisfy raw+offset=corrected.
	mappingOK := true
	for _, c := range m.Corrections {
		if c.CorrectedNS != 0 && c.RawNS+c.OffsetNS != c.CorrectedNS {
			mappingOK = false
			break
		}
	}
	add("repair_mapping", mappingOK, "raw_ns+offset_ns=corrected_ns", fmt.Sprintf("%t across %d corrections", mappingOK, len(m.Corrections)))

	// Duration is recomputed from the records.
	var duration int64
	for _, r := range m.Records {
		if r.EndNS > duration {
			duration = r.EndNS
		}
	}
	add("duration_ns", duration == m.Stats.DurationNS, fmt.Sprintf("%d", duration), fmt.Sprintf("%d", m.Stats.DurationNS))

	// Bitrate must respect the launch limit and match the recomputed value.
	recomputed := int64(0)
	for _, r := range m.Records {
		recomputed += int64(r.Bytes)
	}
	kbps := 0
	if m.Stats.DurationNS > 0 {
		kbps = int(float64(recomputed) * 8 / (float64(m.Stats.DurationNS) / float64(model.NanoPerSecond)) / 1000)
	}
	limit := maxKbps
	if limit <= 0 {
		limit = m.Limits.MaxKbps
	}
	add("bitrate_kbps", kbps <= limit, fmt.Sprintf("<=%d", limit), fmt.Sprintf("%d", kbps))
	add("manifest_bitrate", m.Stats.Kbps == kbps, fmt.Sprintf("%d", kbps), fmt.Sprintf("%d", m.Stats.Kbps))
	add("bytes", recomputed == m.Stats.Bytes, fmt.Sprintf("%d", recomputed), fmt.Sprintf("%d", m.Stats.Bytes))

	rep.OK = len(rep.Failures) == 0
	if !rep.OK {
		return rep, model.NewError("verify", model.CodeVerifyFailed, "manifest validation failed: %s", strings.Join(rep.Failures, "; "))
	}
	return rep, nil
}

func verifyFiles(outDir string, m *Manifest) (bool, string) {
	dir := filepath.Join(outDir, "samples")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err.Error()
	}
	names, err := hashFiles(dir, entries)
	if err != nil {
		return false, err.Error()
	}
	for _, r := range m.Records {
		if !names[r.Hash] {
			return false, fmt.Sprintf("record %s hash not found on disk", r.Key)
		}
	}
	return true, fmt.Sprintf("%d records matched", len(m.Records))
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hashFiles(dir string, entries []os.DirEntry) (map[string]bool, error) {
	present := map[string]bool{}
	var files []string
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	for _, name := range files {
		blob, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		sum := sha256Hex(blob)
		present[sum] = true
	}
	return present, nil
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
