package archive

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
)

// JobMode distinguishes a fresh demo run from a resume of an interrupted one.
type JobMode string

const (
	ModeDemo   JobMode = "demo"
	ModeResume JobMode = "resume"
)

// JobConfig is the fully-resolved job description.
type JobConfig struct {
	Dir      string
	Seed     int64
	Budget   int64
	Mode     JobMode
	Scenario Scenario
	Params   Params
	// InterruptAfter makes the demo stop right after the named stage's
	// checkpoint is durable, simulating a crash without corrupting state.
	InterruptAfter Stage
}

// Exit codes are part of the CLI contract.
const (
	ExitOK      = 0
	ExitCorrupt = 2
	ExitFailure = 1
)

// Result is everything the CLI prints.
type Result struct {
	Files        Files
	Analysis     *Analysis
	Recovery     *RecoveryResult
	Entries      []Entry
	Manifest     *Manifest
	ManifestRaw  []byte
	ManifestSHA  string
	RestoreStats RestoreStats
	Plan         BudgetPlan
	Resumed      bool
	Interrupted  bool
	SkippedWrite int
	Code         int
}

// Job owns the on-disk state directory layout.
type Job struct {
	cfg JobConfig
	dir string
	w   io.Writer
}

// Dir returns the job state directory (one per scenario and seed).
func (j *Job) Dir() string { return j.dir }

// Paths within a job directory.
func (j *Job) checkpointPath() string { return filepath.Join(j.dir, "checkpoint.json") }
func (j *Job) manifestPath() string   { return filepath.Join(j.dir, "manifest.json") }
func (j *Job) restoredPath() string   { return filepath.Join(j.dir, "restored.bin") }

// NewJob prepares a job directory. The directory name embeds the scenario so
// normal and fault runs never share checkpoints.
func NewJob(cfg JobConfig, w io.Writer) (*Job, error) {
	if cfg.Dir == "" {
		return nil, fmt.Errorf("%w: job directory is empty", ErrBadInput)
	}
	cfg.Params.Seed = cfg.Seed
	cfg.Params.Budget = cfg.Budget
	cfg.Params = cfg.Params.Normalized()
	dir := filepath.Join(cfg.Dir, fmt.Sprintf("seed%d-%s", cfg.Seed, cfg.Scenario))
	return &Job{cfg: cfg, dir: dir, w: w}, nil
}

// jobName is the logical task identity used in the checkpoint.
func (j *Job) jobName() string {
	return fmt.Sprintf("%s/%s/seed%d/budget%d", j.cfg.Scenario, j.cfg.Params.Key(j.cfg.Scenario), j.cfg.Seed, j.cfg.Budget)
}

// Run executes the pipeline: scan, validate, restore, summarize. Each stage
// writes its checkpoint before doing work, so an interruption at any point
// leaves a state that resume can trust.
func (j *Job) Run(files Files, a *Analysis) (*Result, error) {
	if err := ValidateInputs(files); err != nil {
		return nil, err
	}
	lock, err := acquireJobLock(j.dir)
	if err != nil {
		return nil, err
	}
	defer lock.release()

	res := &Result{Files: files, Analysis: a}
	jobName := j.jobName()
	params := j.cfg.Params

	cp, err := ReadCheckpoint(j.checkpointPath())
	resumed := true
	if errors.Is(err, ErrCheckpointMissing) {
		resumed = false
		cp = &Checkpoint{
			Version: SchemaVersion, Schema: SchemaVersion, Job: jobName,
			Key: params.Key(j.cfg.Scenario), InputDigest: InputDigest(files), Inputs: refsFor(files),
			Params: params, Stage: StageScan,
		}
	} else if err != nil {
		return nil, err
	} else if verr := ValidateCheckpoint(cp, jobName, params, files, j.cfg.Scenario); verr != nil {
		return nil, verr
	}
	res.Resumed = resumed

	// Restored clusters that a previous run durably recorded.
	already := map[string]bool{}
	for _, k := range cp.Restored {
		already[k] = true
	}

	// --- scan ---
	cp.Stage = StageScan
	if err := j.checkpoint(cp); err != nil {
		return nil, err
	}
	if j.stop(StageScan, cp, res) {
		return res, nil
	}
	// --- validate ---
	cp.Stage = StageValidate
	markCompleted(cp, StageScan)
	if err := j.checkpoint(cp); err != nil {
		return nil, err
	}
	a.Validate()
	if j.stop(StageValidate, cp, res) {
		return res, nil
	}
	// --- restore ---
	cp.Stage = StageRestore
	markCompleted(cp, StageValidate)
	if err := j.checkpoint(cp); err != nil {
		return nil, err
	}
	recovery := Restore(a, RecoveryOptions{
		Params: params, Budget: params.Budget, Part: "media", Already: already,
	})
	res.Recovery = recovery
	res.Plan = recovery.Budget

	// Drop any uncommitted tail from a crashed run, then append and commit
	// one cluster at a time. The checkpoint's RestoredBytes is the committed
	// prefix length, so a crash between append and checkpoint can only repeat
	// bytes that the next resume truncates away; a recorded cluster is never
	// written twice.
	if _, err := CommitRestored(j.restoredPath(), cp.RestoredBytes); err != nil {
		return nil, err
	}
	for _, c := range recovery.Clusters {
		if c.Written {
			continue
		}
		if err := AppendRestored(j.restoredPath(), c.Bytes); err != nil {
			return nil, err
		}
		cp.Restored = append(cp.Restored, c.Key)
		cp.RestoredBytes += int64(len(c.Bytes))
		sort.Strings(cp.Restored)
		if err := j.checkpoint(cp); err != nil {
			return nil, err
		}
	}
	if j.stop(StageRestore, cp, res) {
		return res, nil
	}
	// --- summarize ---
	cp.Stage = StageSummarize
	markCompleted(cp, StageRestore)
	if sha, err := FileSHA256(j.restoredPath()); err == nil {
		cp.RestoredSHA = sha
	}
	if err := j.checkpoint(cp); err != nil {
		return nil, err
	}
	res.RestoreStats = SummarizeRestore(recovery)
	// The manifest reports what is durably on disk, not only what this
	// invocation appended, so a resumed run still shows the whole output.
	if sha, size, err := RecoveredFile(j.restoredPath(), cp.RestoredBytes); err == nil {
		res.RestoreStats.SHA256 = sha
		res.RestoreStats.Bytes = size
		cp.RestoredBytes = size
	}
	var budgetAnoms []AnomalyError
	budgetAnoms = append(budgetAnoms, recovery.Budget.Anomalies...)
	entries := BuildEntries(a.MediaAnomalies(), a.RTPAnomalies, budgetAnoms, recovery.StatusBy, recovery.Blocks, a.Media.Clusters)
	res.Entries = entries

	m := j.buildManifest(res, params, already)
	raw, err := ManifestBytes(m)
	if err != nil {
		return nil, err
	}
	res.Manifest = m
	res.ManifestRaw = raw
	res.ManifestSHA = ManifestDigest(raw)
	m.Summary.ManifestSHA256 = res.ManifestSHA

	if err := writeFileAtomic(j.manifestPath(), raw); err != nil {
		return nil, err
	}
	cp.Stage = StageDone
	markCompleted(cp, StageSummarize)
	cp.ManifestSHA = res.ManifestSHA
	if err := j.checkpoint(cp); err != nil {
		return nil, err
	}
	res.Code = ExitOK
	if a.Damaged() {
		res.Code = ExitCorrupt
	}
	return res, nil
}

// stop implements deterministic interruption: it records the stage checkpoint
// and returns true when this stage is the configured stop point.
func (j *Job) stop(st Stage, cp *Checkpoint, res *Result) bool {
	if j.cfg.InterruptAfter == "" || j.cfg.InterruptAfter != st {
		return false
	}
	cp.Note = "interrupted after " + string(st)
	if err := j.checkpoint(cp); err != nil {
		return true
	}
	// A deliberate interruption is the successful completion of what was
	// asked (run up to this checkpoint), so it exits 0. Resume continues.
	res.Code = ExitOK
	res.Interrupted = true
	return true
}

func (j *Job) checkpoint(cp *Checkpoint) error {
	if err := WriteCheckpointAtomic(j.checkpointPath(), cp); err != nil {
		return fmt.Errorf("%w: %v", ErrStateError, err)
	}
	return nil
}

// ErrStateError marks filesystem/state failures that map to exit code 1.
var ErrStateError = errors.New("state error")

// buildManifest assembles the deterministic manifest from the run.
func (j *Job) buildManifest(res *Result, params Params, already map[string]bool) *Manifest {
	a := res.Analysis
	rec := res.Recovery
	sum := Summary{
		MediaBytes:        int64(len(res.Files.Media)),
		RTPBytes:          int64(len(res.Files.RTP)),
		InputBytes:        int64(len(res.Files.Media)) + int64(len(res.Files.RTP)),
		PacketsReceived:   a.RTPStats.Received,
		PacketsOrdered:    a.RTPStats.Ordered,
		DuplicatePackets:  a.RTPStats.Duplicates,
		ReorderedPackets:  a.RTPStats.Reordered,
		MissingPackets:    a.RTPStats.Missing,
		MissingBursts:     a.RTPStats.Bursts,
		RestoredItems:     rec.RestoredCnt,
		SkippedItems:      rec.Skipped,
		FailedItems:       rec.Failed,
		DeferredItems:     rec.Deferred,
		DeferredIntervals: len(rec.Budget.Deferred),
		// The estimate is what the planner projected it would copy (the sum
		// of all validated intervals); spend is what was admitted under the
		// budget. Their difference is the budget shortfall, not a rounding
		// error.
		BudgetEstimated: rec.Budget.NeededBytes,
		BudgetSpent:     rec.Budget.SpentBytes,
		BudgetDeviation: rec.Budget.NeededBytes - rec.Budget.SpentBytes,
		RestoredSHA256:  res.RestoreStats.SHA256,
		InputDigest:     InputDigest(res.Files),
		JobKey:          params.Key(j.cfg.Scenario),
	}
	m := &Manifest{
		Schema:    SchemaVersion,
		Job:       j.jobName(),
		Seed:      j.cfg.Seed,
		Params:    params,
		Summary:   sum,
		Entries:   res.Entries,
		Anomalies: allAnomalies(a, rec),
	}
	if len(rec.Budget.Deferred) > 0 {
		m.Note = fmt.Sprintf("%d interval(s) deferred by budget", len(rec.Budget.Deferred))
	}
	return m
}

// deferredEntryCount counts the entries whose verdict is a budget deferral, so
// the summary agrees with the per-interval rows a reader sees.
func deferredEntryCount(entries []Entry) int {
	n := 0
	for _, e := range entries {
		if e.Conclusion == ConclusionDeferred {
			n++
		}
	}
	return n
}

// allAnomalies lists every anomaly including budget deferrals, sorted
// canonically. Duplicates are removed because a deferral can be reported by
// both the planner and a block verdict.
func allAnomalies(a *Analysis, rec *RecoveryResult) []AnomalyError {
	out := append([]AnomalyError(nil), a.AllAnomalies()...)
	out = append(out, rec.Budget.Anomalies...)
	SortAnomalies(out)
	dedup := out[:0]
	for i, an := range out {
		if i > 0 && sameAnomaly(out[i-1], an) {
			continue
		}
		dedup = append(dedup, an)
	}
	return dedup
}

func sameAnomaly(a, b AnomalyError) bool {
	return a.Code == b.Code && a.Part == b.Part && a.Source == b.Source &&
		a.Offset == b.Offset && a.Interval == b.Interval && a.Track == b.Track
}

// writeFileAtomic replaces path with data via rename.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".file-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		return err
	}
	return os.Rename(name, path)
}
