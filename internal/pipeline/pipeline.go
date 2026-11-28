// Package pipeline wires the clock, subtitle, asset, MP4, RTP, cache,
// checkpoint and report packages into a resumable incremental pipeline.
// It owns cache provenance rules, stage resumption, rollback and fault
// injection; every other package stays a reusable library.
package pipeline

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"archivectl/internal/asset"
	"archivectl/internal/cache"
	"archivectl/internal/checkpoint"
	"archivectl/internal/clock"
	"archivectl/internal/mp4"
	"archivectl/internal/report"
	"archivectl/internal/rtp"
	"archivectl/internal/subtitle"
)

// Exit codes form the CLI contract.
const (
	ExitOK       = 0
	ExitInput    = 2 // input damaged but reported
	ExitRecovery = 3 // recovery or rollback failed
)

// Role tags an input file's purpose.
type Role string

const (
	RoleVideo    Role = "video"
	RoleSubtitle Role = "subtitle"
	RoleRTP      Role = "rtp"
)

// Input is one declared input file. Program groups versions of the same show.
type Input struct {
	Path    string
	Role    Role
	Program string
	// Priority is an explicit ordering hint; 0 means none.
	Priority int
	// SpanStart and SpanEnd optionally place this version on the program
	// timeline (nanoseconds). Zero values default to [0, media duration].
	SpanStart int64
	SpanEnd   int64
}

// Options configures a pipeline run.
type Options struct {
	WorkDir    string
	CacheDir   string
	Checkpoint string
	RunID      string
	Case       string
	Inputs     []Input
	Rules      asset.RuleSet
	Priority   []asset.PriorityRule
	// Required declares tracks a program must carry even when no input of
	// that kind was supplied. A declared-but-absent track is reported missing;
	// without a requirement, only observed tracks are checked.
	Required map[string][]Role
	// TargetBps optionally declares the nominal encode bitrate per input path.
	TargetBps map[string]float64
	// MaxInputBytes bounds how much of a single non-streamed input (subtitle
	// or RTP capture) may be read into memory. 0 means 64 MiB.
	MaxInputBytes int64
	// MaxCacheBytes bounds the on-disk cache size. 0 means 256 MiB.
	MaxCacheBytes int64
	Now           func() int64
	// FailStage, when set, injects a failure at the end of that stage.
	FailStage string
	// InterruptAtStage simulates a hard interruption just after that stage's
	// checkpoint was durably written. The completed checkpoint survives, so a
	// later run resumes from the following stage.
	InterruptAtStage string
	// TearCheckpointWrite makes this run's first checkpoint save simulate a
	// power loss: the temp file is written but the atomic rename never
	// happens.
	TearCheckpointWrite bool
	// TearPreviousCheckpointAt makes the checkpoint save that follows the
	// named stage simulate a power loss, so the next run finds only a stray
	// .tmp and must purge it before resuming.
	TearPreviousCheckpointAt string
	// SkipCheckpointWrite lets the verify command dry-run without writing.
	SkipCheckpointWrite bool
}

// CacheEvent records one validated cache probe for later reporting.
type CacheEvent struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"`   // content | container | subtitle
	Status  string `json:"status"` // hit | miss | source_mismatch | digest_mismatch | processor_mismatch
	Rebuilt bool   `json:"rebuilt"`
}

// Run is the result of one pipeline execution.
type Run struct {
	Manifest    report.Manifest
	Digest      string
	Previous    string
	SameDigest  bool
	ExitCode    int
	Recovery    checkpoint.Recovery
	Rollback    *checkpoint.Rollback
	CacheStats  cache.Stats
	CacheEvents []CacheEvent
	Indexes     map[string]*mp4.Index
	Subtitles   map[string]subtitle.Result
	RTP         map[string]*rtp.Timeline
	Errors      []report.ErrorRecord
}

// Engine executes the pipeline. All state that must survive a run lives in
// the work directory.
type Engine struct {
	opts  Options
	store *cache.Store
	ckpt  *checkpoint.Store
	st    *checkpoint.State
	now   func() int64

	results   map[string]*mp4.Index
	subs      map[string]subtitle.Result
	rtps      map[string]*rtp.Timeline
	errors    []report.ErrorRecord
	events    []CacheEvent
	stats     cache.Stats
	hits      int
	misses    int
	srcMiss   int
	digMiss   int
	procMis   int
	contentOK int
	damaged   bool

	inputs   []Input
	programs []string
}

// New prepares an engine; the caller invokes Run.
func New(opts Options) (*Engine, error) {
	if opts.WorkDir == "" {
		return nil, clock.New(clock.CodeInput, clock.ErrInput, "work dir required")
	}
	if opts.CacheDir == "" {
		opts.CacheDir = filepath.Join(opts.WorkDir, "cache")
	}
	if opts.Checkpoint == "" {
		opts.Checkpoint = filepath.Join(opts.WorkDir, "checkpoints")
	}
	if opts.RunID == "" {
		opts.RunID = "default"
	}
	if opts.Now == nil {
		opts.Now = func() int64 { return 0 }
	}
	if err := os.MkdirAll(opts.WorkDir, 0o755); err != nil {
		return nil, clock.Wrap(clock.CodeInput, err)
	}
	store, err := cache.Open(cache.Options{Root: opts.CacheDir, MaxBytes: opts.MaxCacheBytes, Now: opts.Now})
	if err != nil {
		return nil, err
	}
	ck, err := checkpoint.Open(checkpoint.Options{Dir: opts.Checkpoint, Now: opts.Now})

	if err != nil {
		return nil, err
	}
	e := &Engine{
		opts:    opts,
		store:   store,
		ckpt:    ck,
		now:     opts.Now,
		results: map[string]*mp4.Index{},
		subs:    map[string]subtitle.Result{},
		rtps:    map[string]*rtp.Timeline{},
		inputs:  canonicalInputs(opts.Inputs),
	}
	return e, nil
}

// canonicalInputs sorts inputs deterministically and de-duplicates paths.
func canonicalInputs(in []Input) []Input {
	seen := map[string]bool{}
	var out []Input
	for _, i := range in {
		if i.Path == "" || seen[i.Path] {
			continue
		}
		seen[i.Path] = true
		if i.Program == "" {
			i.Program = "default"
		}
		out = append(out, i)
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Program != out[b].Program {
			return out[a].Program < out[b].Program
		}
		if out[a].Role != out[b].Role {
			return out[a].Role < out[b].Role
		}
		return out[a].Path < out[b].Path
	})
	return out
}

// addError records a cross-module error. An error that makes the run's inputs
// unfit for a clean result marks the run as damaged (exit 2) even though it is
// fully reported and the pipeline recovered far enough to continue.
func (e *Engine) addError(module, code string, offset int64, line int, detail string, recovered bool, stage string) {
	e.errors = append(e.errors, report.ErrorRecord{
		Module: module, Code: code, Offset: offset, Line: line,
		Detail: detail, Recovered: recovered, Stage: stage,
	})
}

// markDamaged flags the input set as carrying a reported but real defect.
func (e *Engine) markDamaged() { e.damaged = true }

// addClockError records a clock.Error keeping code, offset and line.
func (e *Engine) addClockError(module string, err error, recovered bool, stage string) {
	e.addError(module, clock.CodeOf(err), clock.OffsetOf(err), clock.LineOf(err), err.Error(), recovered, stage)
}

// loadOrCreateState loads the checkpoint or allocates a fresh one.
func (e *Engine) loadOrCreateState() (*checkpoint.Recovery, error) {
	st, err := e.ckpt.Load(e.opts.RunID)
	if err != nil {
		// No checkpoint (or corrupt): start fresh, but a corrupt file is
		// reported rather than silently overwritten.
		if clock.CodeOf(err) == clock.CodeCheckpoint {
			e.addClockError("checkpoint", err, false, checkpoint.StageDiscover)
		}
		st = checkpoint.NewState(e.opts.RunID, e.opts.WorkDir, e.now())
	}
	e.st = st
	rec := checkpoint.PlanRecovery(st)
	return &rec, nil
}

// save writes the checkpoint unless the save is interrupted or suppressed.
func (e *Engine) save() error {
	if e.opts.SkipCheckpointWrite {
		return nil
	}
	return e.ckpt.Save(e.st)
}

// fingerprintFile computes the raw digest and stat size for an input.
// readInput reads a whole input with an explicit memory cap so a hostile or
// oversized file is reported instead of exhausting memory.
func (e *Engine) readInput(path string) ([]byte, error) {
	limit := e.opts.MaxInputBytes
	if limit <= 0 {
		limit = 64 << 20
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, clock.Wrap(clock.CodeInput, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, clock.Wrap(clock.CodeInput, err)
	}
	if st.Size() > limit {
		return nil, clock.New(clock.CodeInput, clock.ErrInput,
			fmt.Sprintf("%s is %d bytes, exceeding the %d-byte input limit", path, st.Size(), limit))
	}
	data := make([]byte, st.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, clock.Wrap(clock.CodeInput, err)
	}
	return data, nil
}

func (e *Engine) fingerprintFile(path string) (string, int64, error) {
	digest, size, err := asset.DigestFile(path)
	if err != nil {
		return "", 0, err
	}
	return digest, size, nil
}

// stageInputFingerprint derives the per-stage input fingerprint from the
// inputs that stage actually consumes.
func (e *Engine) stageInputFingerprint(stage string) (string, error) {
	h := asset.NewDigest()
	asset.WriteString(h, stage)
	for _, in := range e.inputs {
		if !stageConsumes(stage, in.Role) {
			continue
		}
		digest, size, err := e.fingerprintFile(in.Path)
		if err != nil {
			return "", err
		}
		asset.WriteString(h, in.Path)
		asset.WriteString(h, digest)
		asset.WriteInt(h, size)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func stageConsumes(stage string, role Role) bool {
	switch stage {
	case checkpoint.StageIndex:
		return role == RoleVideo
	case checkpoint.StageSubtitle:
		return role == RoleSubtitle || role == RoleRTP
	case checkpoint.StageMerge, checkpoint.StageReport:
		return true
	}
	return false
}

// ProgramInfo groups inputs by program for the merge stage.
type programInputs struct {
	key    string
	videos []Input
	subs   []Input
	rtps   []Input
}

// groupPrograms builds the program map in deterministic key order.
func (e *Engine) groupPrograms() []programInputs {
	byKey := map[string]*programInputs{}
	for _, in := range e.inputs {
		g, ok := byKey[in.Program]
		if !ok {
			g = &programInputs{key: in.Program}
			byKey[in.Program] = g
		}
		switch in.Role {
		case RoleVideo:
			g.videos = append(g.videos, in)
		case RoleSubtitle:
			g.subs = append(g.subs, in)
		case RoleRTP:
			g.rtps = append(g.rtps, in)
		}
	}
	var keys []string
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]programInputs, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byKey[k])
	}
	return out
}

// rtpTimelines returns parsed RTP timelines for a program in input order.
func (e *Engine) programRTP(g programInputs) []*rtp.Timeline {
	var out []*rtp.Timeline
	for _, in := range g.rtps {
		if tl, ok := e.rtps[in.Path]; ok && tl != nil {
			out = append(out, tl)
		}
	}
	return out
}

// errorsForStage filters recorded errors to a stage for recovery decisions.
func (e *Engine) errorsForStage(stage string) []report.ErrorRecord {
	var out []report.ErrorRecord
	for _, er := range e.errors {
		if er.Stage == stage {
			out = append(out, er)
		}
	}
	return out
}

// ensureUtf8Safe is a defensive check that report text stays valid JSON.
func ensureUtf8Safe(s string) string { return strings.ToValidUTF8(s, "�") }

var _ = ensureUtf8Safe
