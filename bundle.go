package archive

import (
	"crypto/sha256"
	"fmt"
	"io"
	"sort"
	"strings"
)

// ScenarioResult is one scenario's contribution to a bundle run.
type ScenarioResult struct {
	Scenario    Scenario
	Result      *Result
	Interrupted bool
	Error       error
}

// BundleResult is the outcome of running every scenario in order.
type BundleResult struct {
	Scenarios []ScenarioResult
	SHA256    string
	Code      int
}

// RunBundle executes every requested scenario in AllScenarios order. Each
// scenario gets its own job directory, so checkpoints never collide. When
// interruptAfter is non-empty the bundle stops after the first scenario that
// reaches that stage, simulating a crash between scenarios.
func RunBundle(cfg JobConfig, scenarios []Scenario, w io.Writer, interruptAfter Stage) (*BundleResult, error) {
	return RunBundleWithFiles(cfg, scenarios, nil, w, interruptAfter)
}

// RunBundleWithFiles is RunBundle with explicit caller-supplied inputs. A nil
// or missing map entry falls back to the scenario generator, which is how the
// demo and the local-file mode share one pipeline.
func RunBundleWithFiles(cfg JobConfig, scenarios []Scenario, inputs map[Scenario]Files, w io.Writer, interruptAfter Stage) (*BundleResult, error) {
	b := &BundleResult{}
	for _, sc := range scenarios {
		// Once a scenario has been interrupted, later scenarios are left
		// untouched; the resume run will start them from scratch.
		if interruptAfter != "" && len(b.Scenarios) > 0 {
			break
		}
		scCfg := cfg
		scCfg.Scenario = sc
		if sc == ScenarioTight {
			scCfg.Budget = TightBudget(cfg.Budget)
			scCfg.Params.Budget = scCfg.Budget
		}
		files, ok := inputs[sc]
		if !ok || len(files.Media) == 0 {
			files = ScenarioFiles(scCfg.Seed, sc)
		}
		analysis := ScanInputs(files, scCfg.Params)
		job, err := NewJob(scCfg, w)
		if err != nil {
			return nil, err
		}
		sr := ScenarioResult{Scenario: sc}
		if interruptAfter != "" {
			job.cfg.InterruptAfter = interruptAfter
		}
		sr.Result, sr.Error = job.Run(files, analysis)
		sr.Interrupted = interruptAfter != "" && sr.Error == nil && sr.Result != nil && sr.Result.Interrupted
		if sr.Error != nil {
			b.Scenarios = append(b.Scenarios, sr)
			b.Code = ExitFailure
			break
		}
		b.Scenarios = append(b.Scenarios, sr)
		if sr.Interrupted {
			break
		}
	}
	b.SHA256 = bundleDigest(b)
	b.Code = bundleCode(b)
	return b, nil
}

// bundleDigest hashes the sorted per-scenario manifest digests. An interrupted
// or failed scenario contributes nothing, so the digest can only match a clean
// run after every scenario has produced its manifest.
func bundleDigest(b *BundleResult) string {
	lines := make([]string, 0, len(b.Scenarios))
	for _, s := range b.Scenarios {
		if s.Result == nil || s.Result.ManifestSHA == "" {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s %s", s.Scenario, s.Result.ManifestSHA))
	}
	sort.Strings(lines)
	if len(lines) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n"))
	return HashHex(sum[:])
}

func bundleCode(b *BundleResult) int {
	code := ExitOK
	for _, s := range b.Scenarios {
		if s.Error != nil {
			return ExitFailure
		}
		if s.Result != nil && s.Result.Code == ExitFailure {
			return ExitFailure
		}
		if s.Interrupted {
			// A requested stop is a partial success; resume finishes it.
			continue
		}
		if s.Result != nil && s.Result.Code == ExitCorrupt {
			code = ExitCorrupt
		}
	}
	return code
}

// BundleSummary renders the full terminal report: one block per scenario and a
// final bundle digest that must be identical across interrupted and clean runs.
func BundleSummary(b *BundleResult, cfg JobConfig, mode string) string {
	var out strings.Builder
	allManifests := true
	for _, s := range b.Scenarios {
		r := s.Result
		if r == nil {
			fmt.Fprintf(&out, "scenario %s: no result (%v)\n", s.Scenario, s.Error)
			allManifests = false
			continue
		}
		scCfg := cfg
		scCfg.Scenario = s.Scenario
		fmt.Fprintf(&out, "--- scenario %s ---\n", s.Scenario)
		fmt.Fprintf(&out, "%s", ScenarioSummary(r, scCfg))
		if r.ManifestSHA == "" {
			allManifests = false
			fmt.Fprintf(&out, "scenario %s: interrupted before manifest\n", s.Scenario)
		}
	}
	if b.SHA256 == "" {
		fmt.Fprintf(&out, "bundle sha256: (incomplete)\n")
	} else {
		fmt.Fprintf(&out, "bundle sha256: %s\n", b.SHA256)
	}
	switch {
	case allManifests && b.Code == ExitOK:
		fmt.Fprintf(&out, "bundle result: complete (exit %d)\n", ExitOK)
	case allManifests && b.Code == ExitCorrupt:
		fmt.Fprintf(&out, "bundle result: corrupted inputs, manifests complete (exit %d)\n", ExitCorrupt)
	case !allManifests && b.Code == ExitOK:
		fmt.Fprintf(&out, "bundle result: interrupted as requested; run resume to finish (exit %d)\n", ExitOK)
	default:
		fmt.Fprintf(&out, "bundle result: incomplete (exit %d)\n", b.Code)
	}
	return out.String()
}
