// Package pipeline orchestrates the regression stages (parse, reassemble,
// verify, emit) with per-stage checkpoints, a content-addressed cache and
// resumable incremental execution.
package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"rtpregress/internal/cache"
	"rtpregress/internal/checkpoint"
	"rtpregress/internal/fault"
	"rtpregress/internal/frames"
	"rtpregress/internal/rtptrace"
)

// Stage versions: bump when a stage's semantics change; old checkpoints
// then fail validation and the stage reruns.
const (
	ParseVersion      = 1
	ReassembleVersion = 1
	VerifyVersion     = 1
	EmitVersion       = 1
)

// ExitStopAfter is returned when --stop-after halts the run (EX_TEMPFAIL).
const ExitStopAfter = 75

// Options configures one run.
type Options struct {
	InputDir      string
	CacheDir      string
	CheckpointDir string
	StopAfter     string // stage name; checkpoint then exit 75
	Resume        bool   // reuse valid checkpoints
}

// Result is the terminal output of a run.
type Result struct {
	OK           bool   `json:"ok"`
	Frames       int    `json:"frames"`
	Duplicates   int    `json:"duplicates"`
	Reordered    int    `json:"reordered"`
	Lost         int    `json:"lost"`
	OutputSHA256 string `json:"output_sha256,omitempty"`
	Resumed      bool   `json:"resumed"`
	RecoveryMs   int64  `json:"recovery_ms,omitempty"`
	StoppedAfter string `json:"stopped_after,omitempty"`
	ErrorCode    int    `json:"error_code,omitempty"`
	ErrorStage   string `json:"error_stage,omitempty"`
	ErrorOffset  int64  `json:"error_offset,omitempty"`
	OffsetDelta  int64  `json:"offset_delta"`
	Error        string `json:"error,omitempty"`
}

type parseOut struct {
	Manifest frames.Manifest `json:"manifest"`
	TrackID  uint32          `json:"track_id"`
	Samples  int             `json:"samples"`
}

type reassembleOut struct {
	Frames []struct {
		Index uint32 `json:"index"`
		Data  []byte `json:"data"`
	} `json:"frames"`
	Stats    rtptrace.Stats   `json:"stats"`
	Isolated []rtptrace.Range `json:"isolated"`
}

type verifyOut struct {
	Frames []struct {
		Index  uint32 `json:"index"`
		SHA256 string `json:"sha256"`
	} `json:"frames"`
}

type emitOut struct {
	Source   string             `json:"source"`
	TrackID  uint32             `json:"track_id"`
	Frames   []frames.FrameMeta `json:"frames"`
	Stats    rtptrace.Stats     `json:"stats"`
	Isolated []rtptrace.Range   `json:"isolated,omitempty"`
}

func digest(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Run executes the pipeline and returns the result plus the process exit code.
func Run(opts Options) (Result, int) {
	var res Result
	ckpt, err := checkpoint.NewStore(opts.CheckpointDir)
	if err != nil {
		return fail(res, err), 1
	}
	if !opts.Resume {
		if err := ckpt.Clear(); err != nil {
			return fail(res, err), 1
		}
	}
	var cacheStore *cache.Store
	if opts.CacheDir != "" {
		cs, err := cache.NewStore(opts.CacheDir)
		if err != nil {
			return fail(res, err), 1
		}
		cacheStore = cs
	}
	r := &runner{opts: opts, ckpt: ckpt, cache: cacheStore}

	start := time.Now()
	code := r.exec(&res)
	if opts.Resume && res.Resumed {
		res.RecoveryMs = time.Since(start).Milliseconds()
	}
	return res, code
}

func fail(res Result, err error) Result {
	fe := fault.AsError("run", err)
	res.OK = false
	res.ErrorCode = int(fe.Code)
	res.ErrorStage = fe.Stage
	res.ErrorOffset = fe.Offset
	res.Error = fe.Msg
	return res
}

type runner struct {
	opts  Options
	ckpt  *checkpoint.Store
	cache *cache.Store
}

// stage runs one stage, reusing a valid checkpoint when resuming.
func (r *runner) stage(res *Result, seq, version int, name, inputDigest string,
	compute func() ([]byte, error)) ([]byte, error) {
	if r.opts.Resume {
		cp, blob, err := r.ckpt.Load(name)
		if err != nil {
			return nil, err
		}
		if checkpoint.Usable(cp, inputDigest, version) && cp.Seq == seq &&
			digest(blob) == cp.OutputSHA256 {
			res.Resumed = true
			return blob, nil
		}
	}
	blob, err := compute()
	if err != nil {
		return nil, err
	}
	cp := checkpoint.StageCheckpoint{
		Stage: name, Version: version, Seq: seq,
		InputSHA256: inputDigest, OutputSHA256: digest(blob),
	}
	if err := r.ckpt.Save(cp, blob); err != nil {
		return nil, err
	}
	if r.opts.StopAfter == name {
		return blob, errStopAfter
	}
	return blob, nil
}

var errStopAfter = fmt.Errorf("stop-after requested")

func (r *runner) exec(res *Result) int {
	videoPath := filepath.Join(r.opts.InputDir, "video.mp4")
	manifestPath := filepath.Join(r.opts.InputDir, "frames.json")
	tracePath := filepath.Join(r.opts.InputDir, "rtp.bin")

	videoBytes, err := os.ReadFile(videoPath)
	if err != nil {
		*res = fail(*res, fault.New(fault.CodeInternal, "parse", videoPath, -1, "read: %v", err))
		return 1
	}
	manifestBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		*res = fail(*res, fault.New(fault.CodeInternal, "parse", manifestPath, -1, "read: %v", err))
		return 1
	}
	traceBytes, err := os.ReadFile(tracePath)
	if err != nil {
		*res = fail(*res, fault.New(fault.CodeInternal, "reassemble", tracePath, -1, "read: %v", err))
		return 1
	}

	// Stage 1: parse — MP4 boxes, track tables, manifest constraints.
	parseBlob, err := r.stage(res, 0, ParseVersion, "parse",
		digest([]byte("parse"), videoBytes, manifestBytes),
		func() ([]byte, error) { return r.parseStage(videoPath, manifestPath, videoBytes) })
	if err != nil {
		return r.abort(res, err, tracePath)
	}
	var po parseOut
	if err := json.Unmarshal(parseBlob, &po); err != nil {
		*res = fail(*res, err)
		return 1
	}

	// Stage 2: reassemble — RTP dedup, reorder, gap accounting.
	rtpBlob, err := r.stage(res, 1, ReassembleVersion, "reassemble",
		digest([]byte("reassemble"), traceBytes),
		func() ([]byte, error) { return r.reassembleStage(tracePath) })
	if err != nil {
		return r.abort(res, err, tracePath)
	}
	var ro reassembleOut
	if err := json.Unmarshal(rtpBlob, &ro); err != nil {
		*res = fail(*res, err)
		return 1
	}
	res.Duplicates = ro.Stats.Duplicates
	res.Reordered = ro.Stats.Reordered
	res.Lost = ro.Stats.Lost

	// Stage 3: verify — frame digests against manifest and MP4 bytes.
	verifyInput := digest([]byte("verify"), parseBlob, rtpBlob)
	verifyBlob, err := r.stage(res, 2, VerifyVersion, "verify", verifyInput,
		func() ([]byte, error) { return r.verifyStage(videoPath, &po, &ro, verifyInput) })
	if err != nil {
		return r.abort(res, err, tracePath)
	}

	// Stage 4: emit — stable final manifest.
	emitBlob, err := r.stage(res, 3, EmitVersion, "emit",
		digest([]byte("emit"), verifyBlob),
		func() ([]byte, error) { return r.emitStage(&po, &ro) })
	if err != nil {
		return r.abort(res, err, tracePath)
	}

	res.OK = true
	res.Frames = len(po.Manifest.Frames)
	res.OutputSHA256 = digest(emitBlob)
	return 0
}

// abort converts a stage error into the result; errStopAfter exits 75.
func (r *runner) abort(res *Result, err error, tracePath string) int {
	if err == errStopAfter {
		res.StoppedAfter = r.opts.StopAfter
		res.OK = false
		return ExitStopAfter
	}
	// Best-effort RTP stats so partial failures still report reorder data.
	if recs, rerr := rtptrace.ReadTrace(tracePath); rerr == nil {
		if out, perr := rtptrace.Process(tracePath, recs, rtptrace.DefaultWindow); perr == nil {
			res.Duplicates = out.Stats.Duplicates
			res.Reordered = out.Stats.Reordered
			res.Lost = out.Stats.Lost
		}
	}
	*res = fail(*res, err)
	return fault.AsError("run", err).ExitCode()
}
