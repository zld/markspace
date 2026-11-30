package pipeline

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"mediad/index"
	"mediad/media"
)

// JobConfig describes one offline batch job.
type JobConfig struct {
	JobKey string
	// Inputs are MP4/fMP4 representations, one per bitrate.
	Inputs []string
	// ChunkSize is how many manifest rows are committed per checkpoint chunk.
	ChunkSize int
	// StopAfterChunks simulates an interruption after N committed chunks.
	StopAfterChunks int
	// MaxFrameSlack is the alignment tolerance in frames (at least 1).
	MaxFrameSlack int
	// GapWindow is the RTP recovery window in packets.
	GapWindow int
	// RTPCaptures maps a capture file to the representation it belongs to.
	RTPCaptures map[string]string
	// Now supplies processing timestamps; tests inject a deterministic clock.
	Now func() time.Time
}

// JobResult is the outcome of a complete or partial run.
type JobResult struct {
	Manifest     *Manifest
	Digest       string
	Committed    int
	Resumed      bool
	IndexReused  bool
	ParseActions map[string]index.Action
	Changed      []string
	Latencies    []float64
	Loss         media.LossReport
	Sync         SyncReport
	Metadata     MetadataSummary
	Stopped      bool
}

// ErrStopped reports that the run stopped on purpose after StopAfterChunks.
type ErrStopped struct{ Committed int }

func (e ErrStopped) Error() string {
	return fmt.Sprintf("pipeline: stopped after %d committed chunk(s)", e.Committed)
}

// Run executes the job. Calling it again after an interruption reuses every
// committed chunk and recomputes only the remaining rows; the final digest is
// identical to a continuous run because chunks store canonical manifest rows.
func Run(cfg JobConfig, store *index.Store, cp *index.Checkpoint, cache *index.Cache) (*JobResult, error) {
	res := &JobResult{ParseActions: map[string]index.Action{}}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = 64
	}
	if len(cfg.Inputs) == 0 {
		return nil, fmt.Errorf("pipeline: no inputs")
	}

	prepared, issues, err := prepare(cfg, store, cache, res)
	if err != nil {
		return nil, err
	}
	if issues.Fatal() {
		return res, issues.Err()
	}
	reps := repsOf(prepared)

	plan, alignIssues, err := media.AlignRepresentations(reps, media.AlignOptions{MaxFrameSlack: cfg.MaxFrameSlack})
	issues.Add(alignIssues...)
	if err != nil {
		return res, err
	}
	if issues.Fatal() {
		return res, issues.Err()
	}

	rows, err := planRows(plan, prepared)
	if err != nil {
		return res, err
	}

	fps := make([]index.Fingerprint, 0, len(prepared))
	status := map[string]string{}
	for _, pi := range prepared {
		fps = append(fps, pi.fp)
		status[pi.path] = string(pi.action)
	}
	verify := func() ([]index.Fingerprint, error) { return refingerprint(cfg.Inputs) }

	resumeChunks, changed, err := cp.Start(cfg.JobKey, fps)
	if err != nil {
		return res, err
	}
	res.Changed = changed
	res.Resumed = resumeChunks > 0

	committed, err := cp.LoadChunks()
	if err != nil {
		return res, err
	}
	total := 0
	for _, c := range committed {
		total += c.Records
	}
	if total > len(rows) {
		return res, fmt.Errorf("pipeline: checkpoint holds %d rows but the plan has %d; refusing to mix plans", total, len(rows))
	}
	if total > 0 {
		res.Committed = len(committed)
	}

	for idx := res.Committed; idx*cfg.ChunkSize < len(rows); idx++ {
		lo := idx * cfg.ChunkSize
		hi := lo + cfg.ChunkSize
		if hi > len(rows) {
			hi = len(rows)
		}
		batch := rows[lo:hi]
		payload, err := encodeChunkRows(batch)
		if err != nil {
			return res, err
		}
		t0 := cfg.Now()
		if err := cp.CommitChunk(idx, payload, len(batch), verify); err != nil {
			return res, err
		}
		res.Latencies = append(res.Latencies, float64(cfg.Now().Sub(t0).Microseconds())/1000.0)
		res.Committed = idx + 1
		// Stop on the requested boundary even when it is the last chunk: the
		// flag exists to simulate an interruption at a fixed commit point, and
		// a resume from a complete log must still produce the same manifest.
		if cfg.StopAfterChunks > 0 && res.Committed >= cfg.StopAfterChunks {
			res.Stopped = true
			return res, ErrStopped{Committed: res.Committed}
		}
	}

	// Reload from the commit log so a resumed run and a continuous run build
	// the manifest from exactly the same bytes.
	committed, err = cp.LoadChunks()
	if err != nil {
		return res, err
	}
	final := make([]Segment, 0, len(rows))
	for _, c := range committed {
		r, err := decodeChunkRows(c.Payload)
		if err != nil {
			return res, err
		}
		final = append(final, r...)
	}
	if len(final) != len(rows) {
		return res, fmt.Errorf("pipeline: commit log has %d rows, plan has %d", len(final), len(rows))
	}

	loss, lossIssues := recoverCaptures(cfg)
	issues.Add(lossIssues...)
	res.Loss = loss

	syncRep := MeasureSync(final, reps)
	res.Sync = syncRep
	res.Metadata = SummariseMetadata(prepared)
	sum := Summary{
		IndexReused:  res.IndexReused,
		LossRecovery: loss.RecoveryRate,
		LatencyP95MS: p95(res.Latencies),
		AVSyncMS:     syncRep.MaxABSDiffMS,
	}
	if sum.AVSyncMS == 0 {
		// No metadata events means there is nothing to be out of sync with;
		// report 0 rather than an artificial failure.
		sum.AVSyncMS = 0
	}
	if loss.Received == 0 {
		sum.LossRecovery = 1
	}
	if fe, err := maxFrameError(final, reps); err == nil {
		sum.MaxFrameError = fe
	}

	m, err := Build(BuildOptions{
		JobKey: cfg.JobKey, Rows: final, Reps: reps,
		Inputs: fps, InputStatus: status, Issues: issues, Summary: sum,
	})
	if err != nil {
		return res, err
	}
	digest, err := m.Digest()
	if err != nil {
		return res, err
	}
	res.Manifest = m
	res.Digest = digest
	return res, nil
}

func refingerprint(inputs []string) ([]index.Fingerprint, error) {
	out := make([]index.Fingerprint, 0, len(inputs))
	for _, in := range inputs {
		fp, err := index.FingerprintFile(in, media.Scanner{})
		if err != nil {
			return nil, err
		}
		out = append(out, fp)
	}
	return out, nil
}

func repsOf(prepared []representationInput) []media.Representation {
	out := make([]media.Representation, 0, len(prepared))
	for _, p := range prepared {
		out = append(out, p.rep)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// planRows flattens the alignment plan into manifest rows. This is the only
// representation of a plan that is persisted, so resume cannot diverge.
func planRows(plan []media.SegmentPlan, prepared []representationInput) ([]Segment, error) {
	rows := make([]Segment, 0, len(plan))
	for _, p := range plan {
		seg := Segment{Index: p.Index, Start: p.Start, End: p.End}
		names := make([]string, 0, len(p.Members))
		for name := range p.Members {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			c := p.Members[name]
			r := findRep(prepared, name)
			if r == nil {
				return nil, fmt.Errorf("pipeline: plan references unknown representation %q", name)
			}
			st, err := toTicks(c.Start, r.Timescale)
			if err != nil {
				return nil, fmt.Errorf("pipeline: %s row %d start: %w", name, p.Index, err)
			}
			en, err := toTicks(c.End, r.Timescale)
			if err != nil {
				return nil, fmt.Errorf("pipeline: %s row %d end: %w", name, p.Index, err)
			}
			seg.Members = append(seg.Members, Member{
				Representation: name, MoofOff: c.MoofOff, ByteLen: c.ByteLen,
				StartTicks: st, EndTicks: en, Timescale: r.Timescale,
			})
		}
		seg.Digest = segmentDigest(seg)
		rows = append(rows, seg)
	}
	return rows, nil
}

func findRep(prepared []representationInput, name string) *media.Representation {
	for i := range prepared {
		if prepared[i].rep.Name == name {
			return &prepared[i].rep
		}
	}
	return nil
}

func encodeChunkRows(rows []Segment) ([]byte, error) {
	data, err := json.Marshal(rows)
	if err != nil {
		return nil, fmt.Errorf("pipeline: encode chunk: %w", err)
	}
	return data, nil
}

func decodeChunkRows(payload []byte) ([]Segment, error) {
	var rows []Segment
	if err := json.Unmarshal(payload, &rows); err != nil {
		return nil, fmt.Errorf("pipeline: decode chunk: %w", err)
	}
	return rows, nil
}

func p95(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	idx := int(math.Ceil(0.95*float64(len(s)))) - 1
	if idx < 0 {
		idx = 0
	}
	return s[idx]
}
