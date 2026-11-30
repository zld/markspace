// Command regress generates synthetic fixtures, drives the four-stage
// media repair pipeline and prints structured results. Exit codes: 0 on
// success, 2 on input or validation errors, 1 on usage/internal errors.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"mediarepair/internal/model"
	"mediarepair/internal/pipeline"
	"mediarepair/internal/store"
)

// rulesVersion versions the repair rules; artifacts are addressed by it.
const rulesVersion = "v1"

// jumpThreshold is 2 seconds in 90kHz ticks.
var jumpThreshold = model.Instant{Ticks: 180000, Base: model.Timebase{Num: 1, Den: 90000}}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: regress <generate|run|verify> [flags]")
		return 1
	}
	var err error
	var code int
	switch args[0] {
	case "generate":
		code, err = cmdGenerate(args[1:])
	case "run":
		code, err = cmdRun(args[1:])
	case "verify":
		code, err = cmdVerify(args[1:])
	default:
		fmt.Fprintln(os.Stderr, "unknown command:", args[0])
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
	}
	return code
}

func cmdGenerate(args []string) (int, error) {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	out := fs.String("out", "", "output directory for fixtures")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *out == "" {
		return 1, errors.New("--out is required")
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return 1, err
	}
	if err := generateFixtures(*out); err != nil {
		return 1, err
	}
	fmt.Println("generated=valid.m3u8,boundary.mpd,truncated.m3u8")
	fmt.Println("out=" + *out)
	return 0, nil
}

func cmdRun(args []string) (int, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	input := fs.String("input", "", "manifest path (m3u8 or mpd)")
	stateDir := fs.String("state", "", "state directory")
	stopAfter := fs.String("stop-after", "", "stop after this stage (parse|transform|validate|commit)")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *input == "" || *stateDir == "" {
		return 1, errors.New("--input and --state are required")
	}
	res, perr := runPipeline(*input, *stateDir, model.Stage(*stopAfter))
	if perr != nil {
		var merr *model.Error
		if errors.As(perr, &merr) {
			fmt.Println("error=" + merr.Error())
		}
		return 2, perr
	}
	printRunResult(*input, *stateDir, res)
	return 0, nil
}

func cmdVerify(args []string) (int, error) {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	input := fs.String("input", "", "manifest path")
	stateDir := fs.String("state", "", "state directory")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *input == "" || *stateDir == "" {
		return 1, errors.New("--input and --state are required")
	}
	ok, err := printVerify(*input, *stateDir)
	if err != nil {
		return 2, err
	}
	if !ok {
		return 2, errors.New("verification failed")
	}
	return 0, nil
}

// runPipeline executes the pipeline for one manifest.
func runPipeline(input, stateDir string, stopAfter model.Stage) (*pipeline.Result, error) {
	data, err := os.ReadFile(input)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(stateDir)
	if err != nil {
		return nil, err
	}
	r := &pipeline.Runner{
		Store:        st,
		RulesVersion: rulesVersion,
		StageFuncs:   pipeline.MediaStages(jumpThreshold),
	}
	ctx := &pipeline.Context{Root: filepath.Dir(abs(input)), ManifestPath: abs(input)}
	return r.Run(store.Digest(data), data, ctx, stopAfter)
}

func abs(p string) string {
	a, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return a
}

// printRunResult prints the structured run report.
func printRunResult(input, stateDir string, res *pipeline.Result) {
	fmt.Println("task_id=" + res.TaskID)
	fmt.Printf("resumed_from=%s\n", orNone(string(res.ResumedFrom)))
	fmt.Printf("stages_ran=%v\n", res.Ran)
	fmt.Printf("stages_reused=%v\n", res.Reused)
	fmt.Printf("digest_diffs=%d\n", res.DigestDiffs)
	if res.StoppedAfter != "" {
		fmt.Println("stopped_after=" + string(res.StoppedAfter))
	}
	fmt.Println("final_digest=" + res.FinalDigest)

	taskDir := filepath.Join(stateDir, "task-"+res.TaskID)
	var to pipeline.TransformOutput
	if data, err := os.ReadFile(filepath.Join(taskDir, "artifacts", "transform.json")); err == nil {
		if json.Unmarshal(data, &to) == nil {
			fmt.Printf("jumps=%d\n", to.Jumps)
			fmt.Printf("repairs=%d\n", len(to.Repairs))
			for _, r := range to.Repairs {
				fmt.Printf("repair track=%s kind=%s position=%d original=%d@%d/%d repaired=%d offset=%d\n",
					r.TrackID, r.Kind, r.Position,
					r.Original.Ticks, r.Original.Num, r.Original.Den,
					r.Repaired.Ticks, r.Offset.Ticks)
			}
			fmt.Printf("unverifiable=%d\n", len(to.Unverifiable))
		}
	}
	var vr verifyReport
	if data, err := os.ReadFile(filepath.Join(taskDir, "artifacts", "validate.json")); err == nil {
		if json.Unmarshal(data, &vr) == nil {
			fmt.Printf("segments=%d tracks=%d errors=%d\n", vr.Counts.Segments, vr.Counts.Tracks, vr.Counts.Errors)
			fmt.Printf("duration_diff_ticks=%d\n", vr.DurationDiff.Ticks)
			for _, c := range vr.Checks {
				fmt.Printf("check %s pass=%v detail=%s\n", c.Name, c.Pass, c.Detail)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(taskDir, "output")); err == nil {
		fmt.Println("committed=true")
	}
}

// verifyReport mirrors verify.Report for decoding.
type verifyReport struct {
	Checks []struct {
		Name   string `json:"name"`
		Pass   bool   `json:"pass"`
		Detail string `json:"detail"`
	} `json:"checks"`
	Counts struct {
		Segments int `json:"segments"`
		Tracks   int `json:"tracks"`
		Jumps    int `json:"jumps"`
		Repairs  int `json:"repairs"`
		Errors   int `json:"errors"`
	} `json:"counts"`
	DurationDiff struct {
		Ticks int64 `json:"ticks"`
		Num   int64 `json:"num"`
		Den   int64 `json:"den"`
	} `json:"duration_diff"`
}

// printVerify prints the final verification report; it returns false when
// any check fails or the committed manifest digest does not match.
func printVerify(input, stateDir string) (bool, error) {
	data, err := os.ReadFile(input)
	if err != nil {
		return false, err
	}
	taskID := store.TaskID(store.Digest(data), rulesVersion)
	taskDir := filepath.Join(stateDir, "task-"+taskID)
	var st pipeline.State
	if err := store.LoadJSON(filepath.Join(taskDir, "state.json"), &st); err != nil {
		return false, fmt.Errorf("no completed task state for this input: %w", err)
	}
	ok := true
	var vr verifyReport
	vdata, err := os.ReadFile(filepath.Join(taskDir, "artifacts", "validate.json"))
	if err != nil {
		return false, fmt.Errorf("no validate artifact: %w", err)
	}
	if err := json.Unmarshal(vdata, &vr); err != nil {
		return false, err
	}
	fmt.Printf("segments=%d tracks=%d jumps=%d repairs=%d errors=%d\n",
		vr.Counts.Segments, vr.Counts.Tracks, vr.Counts.Jumps, vr.Counts.Repairs, vr.Counts.Errors)
	fmt.Printf("resume_stage=%s\n", orNone(string(st.LastValid())))
	fmt.Printf("duration_diff_ticks=%d\n", vr.DurationDiff.Ticks)
	if vr.DurationDiff.Ticks > 1 || vr.DurationDiff.Ticks < -1 {
		ok = false
	}
	for _, c := range vr.Checks {
		fmt.Printf("check %s pass=%v detail=%s\n", c.Name, c.Pass, c.Detail)
		if !c.Pass {
			ok = false
		}
	}
	// Manifest digest: committed output must match the commit checkpoint.
	commitRec := st.Record(model.StageCommit)
	if commitRec == nil {
		fmt.Println("manifest_digest_match=false")
		return false, fmt.Errorf("task was never committed")
	}
	committed, err := os.ReadFile(filepath.Join(taskDir, "artifacts", "commit.json"))
	if err != nil {
		return false, err
	}
	digest := store.Digest(committed)
	match := digest == commitRec.OutputDigest
	fmt.Println("manifest_digest=" + digest)
	fmt.Printf("manifest_digest_match=%v\n", match)
	return ok && match, nil
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
