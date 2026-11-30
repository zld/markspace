package task

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"

	"mediad/internal/errorsx"
	"mediad/internal/fixture"
	"mediad/internal/index"
	"mediad/internal/manifest"
	"mediad/internal/media"
	"mediad/internal/quality"
)

// Exit codes mandated by the acceptance contract.
const (
	ExitOK       = 0
	ExitCorrupt  = 2
	ExitTaskFail = 3
	ExitInterrupted = 4
)

// PipelineConfig parameterizes a run.
type PipelineConfig struct {
	WorkDir       string
	ManifestPath  string
	Kind          string // "hls" or "dash"
	RTPCapture    string
	Timescale     uint32
	TargetBps     int
	Params        index.ParamSignature
	// ExpectedSegmentCount is the authoritative on-disk asset count; a
	// partial manifest that references fewer segments is rejected.
	ExpectedSegmentCount int
	InterruptAfter       string // stage name; simulates a crash after that stage
}

// Outcome is the terminal run summary printed by the CLI.
type Outcome struct {
	TargetBps     int    `json:"target_bps"`
	ActualBps     int    `json:"actual_bps"`
	DeviationPct  float64 `json:"deviation_pct"`
	PSNRdB        float64 `json:"psnr_db"`
	AlignmentMs   float64 `json:"alignment_ms"`
	Reused        int    `json:"reused"`
	Recomputed    int    `json:"recomputed"`
	ManifestSHA   string `json:"manifest_sha256"`
	State         string `json:"state"`
}

// Engine wires the index store, task store and pipeline stages.
type Engine struct {
	Index    *index.Store
	Tasks    *CheckpointStore
	Limits   manifest.Limits
}

// NewEngine opens both stores against one SQLite file under workDir.
func NewEngine(workDir string) (*Engine, error) {
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, errorsx.Wrap(errorsx.CatStorage, workDir, -1, err)
	}
	dsn := filepath.Join(workDir, "mediad.db")
	store, err := index.Open(dsn)
	if err != nil {
		return nil, err
	}
	ss, err := OpenState(dsn)
	if err != nil {
		store.Close()
		return nil, err
	}
	return &Engine{
		Index:  store,
		Tasks:  NewCheckpointStore(ss),
		Limits: manifest.DefaultLimits(),
	}, nil
}

// Close releases the database handles.
func (e *Engine) Close() error {
	err1 := e.Tasks.Close()
	err2 := e.Index.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

// Run executes (or resumes) the pipeline for one generated layout.
func (e *Engine) Run(cfg PipelineConfig, lay *fixture.Layout) (*Outcome, error) {
	raw, err := os.ReadFile(cfg.ManifestPath)
	if err != nil {
		return nil, errorsx.Wrap(errorsx.CatMissingSegment, cfg.ManifestPath, -1, err)
	}
	inputDigest := index.SHA256Bytes(raw)
	taskKey := index.TaskKey(inputDigest, cfg.Params)
	rec, _, err := e.Tasks.Enqueue(RunRecord{
		TaskKey: string(taskKey), InputSHA: inputDigest.Hex(),
		ParamsCanonical: cfg.Params.Canonical(),
	})
	if err != nil {
		return nil, err
	}
	if rec.State == StateComplete {
		// Re-running a finished task: every asset is reused and nothing is
		// recomputed. Return the cached metrics with refreshed counters so
		// callers observe the reuse explicitly.
		out, lerr := e.loadOutcome(string(taskKey))
		if lerr != nil {
			return nil, lerr
		}
		out.Reused = out.Reused + out.Recomputed
		out.Recomputed = 0
		return out, nil
	}
	if err := e.Tasks.MarkRunning(string(taskKey)); err != nil {
		return nil, err
	}
	key := string(taskKey)

	// Stage 1: parse. Deterministic, always re-derived; the checkpoint is
	// the durable stage-boundary marker used by recovery.
	pl, err := e.stageParse(key, cfg, raw)
	if err != nil {
		e.failTask(key, err)
		return nil, err
	}
	if cfg.InterruptAfter == StageParse {
		return nil, e.interrupt(key)
	}

	// Stages 2-4 are guarded by their checkpoints: on resume a finished
	// stage is restored rather than re-executed, so output is never
	// appended twice and counters stay stable.
	reused, recomputed := 0, 0
	var scans []*media.SegmentReport
	var align []quality.AlignmentSample
	var manifestSHA index.Digest

	if cp, ok, _ := e.Tasks.GetCheckpoint(key, StageIndex); ok {
		var saved indexCheckpoint
		if err := json.Unmarshal([]byte(cp.ResultJSON), &saved); err != nil {
			return nil, errorsx.Wrap(errorsx.CatStorage, key, -1, err)
		}
		reused, recomputed, scans, align = saved.Reused, saved.Recomputed, saved.Scans, saved.Align
	} else {
		reused, recomputed, scans, align, err = e.stageIndex(key, cfg, pl)
		if err != nil {
			e.failTask(key, err)
			return nil, err
		}
		if cfg.InterruptAfter == StageIndex {
			return nil, e.interrupt(key)
		}
	}

	if cp, ok, _ := e.Tasks.GetCheckpoint(key, StageMerge); ok {
		manifestSHA = index.Digest(cp.ResultSHA)
	} else {
		manifestSHA, err = e.stageMerge(key, cfg, pl, &reused, &recomputed)
		if err != nil {
			e.failTask(key, err)
			return nil, err
		}
	}

	if cp, ok, _ := e.Tasks.GetCheckpoint(key, StageMetrics); ok && cp.ResultJSON != "" {
		var out Outcome
		if err := json.Unmarshal([]byte(cp.ResultJSON), &out); err != nil {
			return nil, errorsx.Wrap(errorsx.CatStorage, key, -1, err)
		}
		if err := e.Tasks.Complete(key, manifestSHA.Hex(), out.Reused, out.Recomputed); err != nil {
			return nil, err
		}
		out.State = string(StateComplete)
		return &out, nil
	}
	out, err := e.stageMetrics(key, cfg, pl, scans, align, reused, recomputed, manifestSHA)
	if err != nil {
		e.failTask(key, err)
		return nil, err
	}
	if err := e.Tasks.Complete(key, manifestSHA.Hex(), out.Reused, out.Recomputed); err != nil {
		return nil, err
	}
	out.State = string(StateComplete)
	return out, nil
}

// indexCheckpoint is the JSON envelope persisted at the index stage so a
// resumed run can restore scan results without touching media again.
type indexCheckpoint struct {
	Reused     int                          `json:"reused"`
	Recomputed int                          `json:"recomputed"`
	Scans      []*media.SegmentReport       `json:"scans"`
	Align      []quality.AlignmentSample    `json:"align"`
}

func (e *Engine) failTask(key string, err error) {
	_ = e.Tasks.Fail(key, err)
}

func (e *Engine) interrupt(key string) error {
	// Leave the task checkpointed (not failed): resume must continue.
	return errorsx.New(errorsx.CatTask, key, -1, "simulated interruption after checkpoint")
}

func (e *Engine) stageParse(key string, cfg PipelineConfig, raw []byte) (*manifest.Playlist, error) {
	// On resume the parse checkpoint proves the manifest was already
	// validated; parsing is cheap and deterministic so it is re-derived
	// rather than cached, while the checkpoint row stays the recovery
	// marker for the stage boundary.
	var pl *manifest.Playlist
	var err error
	if cfg.Kind == "dash" {
		pl, err = manifest.ParseDASH(bytesReader(raw), cfg.ManifestPath, e.Limits)
	} else {
		pl, err = manifest.ParseHLS(bytesReader(raw), cfg.ManifestPath, e.Limits)
	}
	if err != nil {
		return nil, err
	}
	if err := pl.ResolveLocal(cfg.WorkDir); err != nil {
		return nil, err
	}
	if cfg.ExpectedSegmentCount > 0 {
		if err := pl.RequireSegmentsOnDisk(cfg.ExpectedSegmentCount); err != nil {
			return nil, err
		}
	}
	d := index.SHA256Bytes(raw)
	if err := e.Index.UpsertAsset(index.AssetRow{
		Kind: index.KindManifest, AssetKey: "manifest:" + d.Hex()[:16],
		ContentSHA: d.Hex(), EncapsulationSHA: d.Hex(), ProcessorVersion: index.ProcessorVersion,
	}); err != nil {
		return nil, err
	}
	if err := e.Tasks.SaveCheckpoint(Checkpoint{
		TaskKey: key, Stage: StageParse, StageStatus: "complete", ResultSHA: d.Hex(),
	}); err != nil {
		return nil, err
	}
	return pl, nil
}


func collectSegmentKeys(pl *manifest.Playlist) []string {
	var keys []string
	for _, seg := range pl.AllSegments() {
		keys = append(keys, seg.ResolvedPath)
	}
	return keys
}

func taskDigestOf(key string) index.Digest { return index.Digest(key) }

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

func max1(n int) int {
	if n <= 0 {
		return 1
	}
	return n
}

func (e *Engine) mustOnlyTaskKey(t interface {
	Helper()
	Fatalf(string, ...any)
}) string {
	t.Helper()
	row := e.Tasks.db.QueryRow(`SELECT task_key FROM task_runs LIMIT 1`)
	var key string
	if err := row.Scan(&key); err != nil {
		t.Fatalf("no task row: %v", err)
	}
	return key
}
