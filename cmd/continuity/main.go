// Command continuity is the acceptance adapter for the media continuity
// library. It only drives the library over a local working directory and
// prints terminal JSON; there is no GUI or external service dependency.
//
// Usage:
//
//	continuity --selftest [--workdir DIR]
//	continuity --root DIR --manifest NAME --state DIR [--run ID]
//
// Exit codes: 0 all assertions pass, 1 acceptance assertion failed,
// 2 bad arguments or input error.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"continuity/internal/fixture"
	"continuity/internal/pipeline"
)

// SelfTestOutput is the JSON document printed by --selftest. The top
// level fields are exactly the ones the acceptance contract names.
type SelfTestOutput struct {
	Assets      int      `json:"assets"`
	Recomputed  int      `json:"recomputed"`
	Reused      int      `json:"reused"`
	ErrorOffset int64    `json:"error_offset"`
	ResumeMs    int64    `json:"resume_ms"`
	SHA256      string   `json:"sha256"`
	Scenarios   []scenarioResult `json:"scenarios"`
}

type scenarioResult struct {
	Name        string `json:"name"`
	Assets      int    `json:"assets"`
	Recomputed  int    `json:"recomputed"`
	Reused      int    `json:"reused"`
	ErrorOffset int64  `json:"error_offset"`
	SHA256      string `json:"sha256"`
	Pass        bool   `json:"pass"`
	Detail      string `json:"detail,omitempty"`
}

func main() {
	var (
		selftest  = flag.Bool("selftest", false, "generate fixtures and run acceptance scenarios")
		root      = flag.String("root", "", "working directory containing the manifest")
		manifest  = flag.String("manifest", "", "manifest file name relative to root")
		state     = flag.String("state", "", "local directory for index, checkpoint and output")
		runID     = flag.String("run", "run", "run identifier for checkpoint isolation")
		workdir   = flag.String("workdir", "", "directory for selftest data (defaults to temp)")
	)
	flag.Parse()

	if *selftest {
		dir := *workdir
		if dir == "" {
			var err error
			dir, err = os.MkdirTemp("", "continuity-selftest-")
			if err != nil {
				fmt.Fprintln(os.Stderr, "input error:", err)
				os.Exit(2)
			}
			defer os.RemoveAll(dir)
		}
		out, ok := runSelfTest(dir)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintln(os.Stderr, "output error:", err)
			os.Exit(2)
		}
		if !ok {
			os.Exit(1)
		}
		os.Exit(0)
	}

	if *root == "" || *manifest == "" || *state == "" {
		fmt.Fprintln(os.Stderr, "input error: --root, --manifest and --state are required (or use --selftest)")
		os.Exit(2)
	}
	rep, err := pipeline.Run(pipeline.Options{
		Root: *root, ManifestName: *manifest, StateDir: *state,
		RunID: *runID, FailAfter: -1,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "input error:", err)
		os.Exit(2)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(rep); err != nil {
		fmt.Fprintln(os.Stderr, "output error:", err)
		os.Exit(2)
	}
}

// writeNormalTree creates a three-segment HLS workspace covering a 16-bit
// sequence wrap and a VFR middle segment.
func writeNormalTree(root string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	names := []string{"seg0.m4s", "seg1.m4s", "seg2.m4s"}
	seqs := []uint32{65534, 65535, 0} // wraps on the third segment
	bases := []uint64{0, 3000, 6000}
	durations := [][]uint32{
		{3000, 3000},
		{3000, 1500, 4500}, // VFR
		{3000, 3000},
	}
	m3u8 := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n"
	for i, name := range names {
		seg := fixture.Build(fixture.Spec{
			SequenceNumber:  seqs[i],
			TrackID:         1,
			BaseMediaTime:   bases[i],
			Timescale:       90000,
			SampleDurations: durations[i],
		})
		if err := os.WriteFile(filepath.Join(root, name), seg, 0o644); err != nil {
			return err
		}
		m3u8 += "#EXTINF:2.0,\n" + name + "\n"
	}
	m3u8 += "#EXT-X-ENDLIST\n"
	return os.WriteFile(filepath.Join(root, "index.m3u8"), []byte(m3u8), 0o644)
}

func runOnce(root, stateDir, runID string, failAfter int) (*pipeline.Report, error) {
	return pipeline.Run(pipeline.Options{
		Root: root, ManifestName: "index.m3u8", StateDir: stateDir,
		RunID: runID, FailAfter: failAfter,
	})
}

func runSelfTest(base string) (SelfTestOutput, bool) {
	out := SelfTestOutput{ErrorOffset: -1}
	allPass := true
	record := func(s scenarioResult) {
		if !s.Pass {
			allPass = false
		}
		out.Scenarios = append(out.Scenarios, s)
	}

	// scenario 1: normal path, assets == 3
	normalRoot := filepath.Join(base, "normal")
	normalState := filepath.Join(base, "state-normal")
	if err := writeNormalTree(normalRoot); err != nil {
		return out, false
	}
	rep, err := runOnce(normalRoot, normalState, "normal", -1)
	if err != nil {
		record(scenarioResult{Name: "normal", Pass: false, Detail: err.Error()})
		return out, false
	}
	normalPass := len(rep.Assets) == 3 && rep.Recomputed == 3
	record(scenarioResult{
		Name: "normal", Assets: len(rep.Assets), Recomputed: rep.Recomputed,
		Reused: rep.Reused, ErrorOffset: rep.ErrorOffset, SHA256: rep.SHA256,
		Pass: normalPass,
		Detail: failDetail(normalPass, "assets=3 and all recomputed"),
	})
	out.Assets = len(rep.Assets)

	// scenario 2: truncated box reports original offset 0
	corruptRoot := filepath.Join(base, "corrupt")
	corruptState := filepath.Join(base, "state-corrupt")
	if err := writeNormalTree(corruptRoot); err != nil {
		return out, false
	}
	orig, _ := os.ReadFile(filepath.Join(corruptRoot, "seg2.m4s"))
	_ = os.WriteFile(filepath.Join(corruptRoot, "seg2.m4s"),
		fixture.TruncateHeader(orig), 0o644)
	cRep, err := runOnce(corruptRoot, corruptState, "corrupt", -1)
	if err != nil {
		record(scenarioResult{Name: "truncated", Pass: false, Detail: err.Error()})
	} else {
		pass := cRep.ErrorOffset == 0
		record(scenarioResult{
			Name: "truncated", Assets: len(cRep.Assets),
			Recomputed: cRep.Recomputed, Reused: cRep.Reused,
			ErrorOffset: cRep.ErrorOffset, SHA256: cRep.SHA256, Pass: pass,
			Detail: failDetail(pass, "error_offset == 0"),
		})
		out.ErrorOffset = cRep.ErrorOffset
	}

	// scenario 3: change one segment => recomputed 1, reused 2
	changeRoot := filepath.Join(base, "change")
	changeState := filepath.Join(base, "state-change")
	if err := writeNormalTree(changeRoot); err != nil {
		return out, false
	}
	first, err := runOnce(changeRoot, changeState, "change", -1)
	if err != nil {
		record(scenarioResult{Name: "incremental", Pass: false, Detail: err.Error()})
	} else {
		changed := fixture.Build(fixture.Spec{
			SequenceNumber:  65535,
			TrackID:         1,
			BaseMediaTime:   3500,
			Timescale:       90000,
			SampleDurations: []uint32{3000, 1500, 4500},
		})
		_ = os.WriteFile(filepath.Join(changeRoot, "seg1.m4s"), changed, 0o644)
		second, err := runOnce(changeRoot, changeState, "change", -1)
		if err != nil {
			record(scenarioResult{Name: "incremental", Pass: false, Detail: err.Error()})
		} else {
			pass := second.Recomputed == 1 && second.Reused == 2
			record(scenarioResult{
				Name: "incremental", Assets: len(second.Assets),
				Recomputed: second.Recomputed, Reused: second.Reused,
				ErrorOffset: second.ErrorOffset, SHA256: second.SHA256,
				Pass: pass, Detail: failDetail(pass, "recomputed=1 reused=2"),
			})
			out.Recomputed, out.Reused = second.Recomputed, second.Reused
		}
		_ = first
	}

	// scenario 4: interrupted resume yields the same hash as an uninterrupted run
	resumeRoot := filepath.Join(base, "resume")
	resumeState := filepath.Join(base, "state-resume")
	refState := filepath.Join(base, "state-reference")
	if err := writeNormalTree(resumeRoot); err != nil {
		return out, false
	}
	ref, err := runOnce(resumeRoot, refState, "reference", -1)
	if err != nil {
		record(scenarioResult{Name: "resume", Pass: false, Detail: err.Error()})
	} else {
		// first attempt interrupts after one recomputed asset
		_, _ = runOnce(resumeRoot, resumeState, "resume", 1)
		start := time.Now()
		resumed, rerr := runOnce(resumeRoot, resumeState, "resume", -1)
		out.ResumeMs = time.Since(start).Milliseconds()
		if rerr != nil {
			record(scenarioResult{Name: "resume", Pass: false, Detail: rerr.Error()})
		} else {
			pass := resumed.SHA256 == ref.SHA256
			record(scenarioResult{
				Name: "resume", Assets: len(resumed.Assets),
				Recomputed: resumed.Recomputed, Reused: resumed.Reused,
				ErrorOffset: resumed.ErrorOffset, SHA256: resumed.SHA256,
				Pass: pass, Detail: failDetail(pass, "resume hash == reference hash"),
			})
			out.SHA256 = resumed.SHA256
		}
	}
	return out, allPass
}

func failDetail(pass bool, want string) string {
	if pass {
		return ""
	}
	return "assertion failed: expected " + want
}
