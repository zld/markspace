// Command regress is the terminal entry point: it generates fixtures and
// runs the offline regression pipeline.
//
// Usage:
//
//	regress fixture --out DIR
//	regress run --input DIR [--cache DIR] [--checkpoint DIR]
//	            [--stop-after STAGE] [--resume] [--json]
//
// Exit codes: 0 success, 2 corrupt input, 1 argument/internal error,
// 75 when --stop-after halts the run.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"rtpregress/internal/fixture"
	"rtpregress/internal/pipeline"
)

func main() {
	os.Exit(dispatch(os.Args[1:]))
}

func dispatch(args []string) int {
	if len(args) == 0 {
		usage()
		return 1
	}
	switch args[0] {
	case "fixture":
		return cmdFixture(args[1:])
	case "run":
		return cmdRun(args[1:])
	default:
		usage()
		return 1
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  regress fixture --out DIR
  regress run --input DIR [--cache DIR] [--checkpoint DIR] [--stop-after STAGE] [--resume] [--json]`)
}

func cmdFixture(args []string) int {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	out := fs.String("out", "", "output directory for fixture sets")
	if err := fs.Parse(args); err != nil || *out == "" {
		usage()
		return 1
	}
	if err := fixture.Generate(*out); err != nil {
		fmt.Fprintln(os.Stderr, "fixture:", err)
		return 1
	}
	fmt.Printf("fixtures written under %s: good corrupt boundary\n", *out)
	return 0
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	input := fs.String("input", "", "fixture input directory")
	cacheDir := fs.String("cache", "", "content-addressed cache directory")
	ckptDir := fs.String("checkpoint", "", "checkpoint directory")
	stopAfter := fs.String("stop-after", "", "checkpoint this stage then exit 75")
	resume := fs.Bool("resume", false, "resume from valid checkpoints")
	asJSON := fs.Bool("json", false, "emit JSON result")
	if err := fs.Parse(args); err != nil || *input == "" {
		usage()
		return 1
	}
	if *ckptDir == "" {
		*ckptDir = filepath.Join(os.TempDir(), "rtpregress-checkpoint")
	}

	res, code := pipeline.Run(pipeline.Options{
		InputDir:      *input,
		CacheDir:      *cacheDir,
		CheckpointDir: *ckptDir,
		StopAfter:     *stopAfter,
		Resume:        *resume,
	})
	applyExpect(*input, &res)

	if *asJSON {
		data, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(data))
	} else {
		printHuman(res)
	}
	return code
}

// applyExpect compares the located error offset with the fixture's known
// injection offset, when the fixture provides one.
func applyExpect(input string, res *pipeline.Result) {
	data, err := os.ReadFile(filepath.Join(input, "expect.json"))
	if err != nil {
		return
	}
	var expect fixture.Expect
	if err := json.Unmarshal(data, &expect); err != nil {
		return
	}
	if res.ErrorCode != 0 {
		res.OffsetDelta = res.ErrorOffset - expect.ErrorOffset
	}
}

func printHuman(res pipeline.Result) {
	if res.StoppedAfter != "" {
		fmt.Printf("stopped after stage %s (checkpoint saved, exit 75)\n", res.StoppedAfter)
		return
	}
	if !res.OK {
		fmt.Printf("error: stage=%s code=%d offset=%d delta=%d: %s\n",
			res.ErrorStage, res.ErrorCode, res.ErrorOffset, res.OffsetDelta, res.Error)
		return
	}
	fmt.Printf("ok frames=%d duplicates=%d reordered=%d lost=%d output_sha256=%s resumed=%v\n",
		res.Frames, res.Duplicates, res.Reordered, res.Lost, res.OutputSHA256, res.Resumed)
}
