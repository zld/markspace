package pipeline

import (
	"fmt"
	"os"
	"path/filepath"

	"mediacross/internal/clock"
	"mediacross/internal/fixture"
	"mediacross/internal/report"
	"mediacross/internal/task"
)

// CaseNames lists the acceptance cases in a stable order.
var CaseNames = []string{"normal", "damaged", "boundary", "recover"}

// DiagnosticCases are extra scenarios that exercise the dependency and
// verification failure paths. They are not part of the healthy acceptance set;
// the CLI exposes them through --case for operators diagnosing exit status 3.
var DiagnosticCases = []string{"unrecoverable"}

// CaseOutcome is the full result of one named case.
type CaseOutcome struct {
	Name   string
	Result *Result
	// Errors is the number of recorded faults.
	Errors int
	// Note carries a stable, path-free explanation for inspection.
	Note string
	// Passed reports whether the case behaved exactly as its scenario demands.
	// A damaged input that is located correctly passes; a healthy input that
	// fails verification does not.
	Passed bool
	// NotRecovered marks a case whose acceptance failed for a dependency or
	// output-verification reason, which maps to exit status 3.
	NotRecovered bool
	// FirstBlocked and BlockedReason describe the earliest node prevented from
	// running by an upstream failure in the first attempt. They are stable,
	// path-free strings.
	FirstBlocked  string
	BlockedReason string
}

// ExitCode maps an outcome to the documented process exit status.
const (
	ExitOK           = 0
	ExitInputError   = 2
	ExitNotRecovered = 3
)

// RunCase generates its fixtures, executes the case and returns the outcome.
// workDir is the only place this function writes, and it never appears in a
// stable summary.
func RunCase(name, workDir string) (*CaseOutcome, error) {
	switch name {
	case "normal":
		return runNormal(workDir)
	case "damaged":
		return runDamaged(workDir)
	case "boundary":
		return runBoundary(workDir)
	case "recover":
		return runRecover(workDir)
	case "unrecoverable":
		return runUnrecoverable(workDir)
	default:
		return nil, report.New(report.StageManifest, report.ClassManifestInvalid,
			"unknown case %q", name)
	}
}

func caseDir(root, name string) string {
	return filepath.Join(root, name)
}

func runNormal(workDir string) (*CaseOutcome, error) {
	dir := caseDir(workDir, "normal")
	path, err := WriteFixtures(dir, "cam-a.mp4", fixture.MP4Normal())
	if err != nil {
		return nil, err
	}
	manifest := NormalManifest()
	res, err := Execute(Request{
		Manifest:   manifest,
		Paths:      map[string]string{"cam-a": path},
		OutDir:     dir,
		OutputName: "normal.out.mp4",
	})
	out := &CaseOutcome{Name: "normal", Result: res, Errors: res.Summary.ErrorCount()}
	if err != nil {
		out.Note = "remux failed"
		out.NotRecovered = true
		return out, nil
	}
	out.Note = "three tracks, twelve samples, byte delta zero"
	out.Passed = normalPassed(res)
	return out, nil
}

func runDamaged(workDir string) (*CaseOutcome, error) {
	dir := caseDir(workDir, "damaged")
	// The container structure is intact but one sample's declared byte range
	// points past end of file, so the failure is located at that sample's index
	// and input offset rather than at a box boundary.
	data := fixture.MP4ChunkPastEOF(0, 2)
	path, err := WriteFixtures(dir, "cam-a.mp4", data)
	if err != nil {
		return nil, err
	}
	manifest := DamagedManifest()
	res, err := Execute(Request{
		Manifest:   manifest,
		Paths:      map[string]string{"cam-a": path},
		OutDir:     dir,
		OutputName: "damaged.out.mp4",
	})
	out := &CaseOutcome{Name: "damaged", Result: res, Errors: res.Summary.ErrorCount()}
	if err == nil {
		out.Note = "truncated input unexpectedly succeeded"
		return out, nil
	}
	f := firstFault(res.Summary)
	if f != nil && f.Offset > 0 {
		out.Note = fmt.Sprintf("truncated at input offset %d", f.Offset)
		out.Passed = res.Summary.ErrorCount() > 0
	} else {
		out.Note = "truncated input rejected without a location"
	}
	return out, nil
}

func runBoundary(workDir string) (*CaseOutcome, error) {
	dir := caseDir(workDir, "boundary")
	a, err := WriteFixtures(dir, "cam-a.mp4", fixture.MP4Normal())
	if err != nil {
		return nil, err
	}
	// The second source wraps its 32-bit timestamps exactly once, so the
	// unique-only unwrapper must repair it without a silent shift.
	b, err := WriteFixtures(dir, "cam-b.rtp", fixture.RTPWrapped())
	if err != nil {
		return nil, err
	}
	manifest := BoundaryManifest()
	res, err := Execute(Request{
		Manifest:   manifest,
		Paths:      map[string]string{"cam-a": a, "cam-b": b},
		OutDir:     dir,
		OutputName: "boundary.out.mp4",
		Ledger:     task.NewMemoryLedger(),
	})
	out := &CaseOutcome{Name: "boundary", Result: res, Errors: res.Summary.ErrorCount()}
	if err != nil {
		out.Note = "boundary remux failed"
		out.NotRecovered = true
		return out, nil
	}
	corrected := 0
	wrapRepaired := 0
	for _, s := range res.Summary.Samples {
		if s.CorrectionTicks != 0 {
			corrected++
		}
		// A wrapped sample's raw value (near the 32-bit modulus) differs from
		// its repaired value, so both the original time and the repair show.
		if s.PTSFixed != s.PTSRaw && s.Source == "cam-b" {
			wrapRepaired++
		}
	}
	out.Note = fmt.Sprintf("%d samples carry a non-zero switch correction, %d wrapped samples repaired",
		corrected, wrapRepaired)
	out.Passed = corrected > 0 && wrapRepaired > 0 && res.Verification != nil
	return out, nil
}

func runRecover(workDir string) (*CaseOutcome, error) {
	dir := caseDir(workDir, "recover")
	a, err := WriteFixtures(dir, "cam-a.mp4", fixture.MP4Normal())
	if err != nil {
		return nil, err
	}
	// The first attempt reads a source that is missing its declared video
	// track, so the plan stage fails and the mux stage is blocked. The retry
	// reads the complete source with the same ledger.
	broken := fixture.RTPOtherSSRC()
	b, err := WriteFixtures(dir, "cam-b-broken.rtp", broken)
	if err != nil {
		return nil, err
	}
	good, err := WriteFixtures(dir, "cam-b.rtp", fixture.RTPWrapped())
	if err != nil {
		return nil, err
	}
	manifest := RecoverManifest()
	ledger := task.NewMemoryLedger()
	first, err := Execute(Request{
		Manifest:   manifest,
		Paths:      map[string]string{"cam-a": a, "cam-b": b},
		OutDir:     dir,
		OutputName: "recover.out.mp4",
		Ledger:     ledger,
	})
	if err == nil {
		return &CaseOutcome{Name: "recover", Result: first,
			Note: "the broken source was not rejected"}, nil
	}
	blocked := "none"
	reason := "none"
	if first.Run != nil && first.Run.FirstBlocked != nil {
		blocked = first.Run.FirstBlocked.ID
		reason = first.Run.FirstBlocked.Reason
	}
	// Retry with the repaired source and the same ledger: completed work is
	// reused and the sample set is not duplicated.
	second, err2 := Execute(Request{
		Manifest:   manifest,
		Paths:      map[string]string{"cam-a": a, "cam-b": good},
		OutDir:     dir,
		OutputName: "recover.out.mp4",
		Ledger:     ledger,
	})
	out := &CaseOutcome{Name: "recover", Result: second, Errors: first.Summary.ErrorCount(),
		FirstBlocked: blocked, BlockedReason: reason}
	if err2 != nil {
		out.Note = fmt.Sprintf("retry did not recover: first blocked=%s reason=%s", blocked, reason)
		out.NotRecovered = true
		return out, nil
	}
	if second.Summary == nil || len(second.Summary.Samples) == 0 {
		out.Note = "retry produced no samples"
		out.NotRecovered = true
		return out, nil
	}
	// Replaying the recovered invocation must yield the identical sample set and
	// digest; that is what "retry does not duplicate or drop samples" means.
	third, err3 := Execute(Request{
		Manifest:   manifest,
		Paths:      map[string]string{"cam-a": a, "cam-b": good},
		OutDir:     dir,
		OutputName: "recover.out.mp4",
		Ledger:     ledger,
	})
	if err3 != nil {
		out.Note = "replay did not recover"
		return out, nil
	}
	sameCount := len(third.Summary.Samples) == len(second.Summary.Samples)
	sameDigest := third.Summary.Digest() == second.Summary.Digest()
	out.Note = fmt.Sprintf("first_blocked=%s samples=%d replay_same=%t digest_same=%t",
		blocked, len(second.Summary.Samples), sameCount, sameDigest)
	out.Passed = sameCount && sameDigest && second.Verification != nil
	if !out.Passed {
		out.Errors++
		out.NotRecovered = true
	}
	return out, nil
}

// runUnrecoverable keeps the broken source on every attempt. The first blocked
// node is reported, the retry reproduces the same failure, and the case maps to
// exit status 3 so the dependency path is observable end to end.
func runUnrecoverable(workDir string) (*CaseOutcome, error) {
	dir := caseDir(workDir, "unrecoverable")
	a, err := WriteFixtures(dir, "cam-a.mp4", fixture.MP4Normal())
	if err != nil {
		return nil, err
	}
	bad, err := WriteFixtures(dir, "cam-b.mp4", fixture.MP4WithoutTrack(1))
	if err != nil {
		return nil, err
	}
	manifest := RecoverManifest()
	manifest.Case = "unrecoverable"
	ledger := task.NewMemoryLedger()
	first, err := Execute(Request{
		Manifest: manifest, Paths: map[string]string{"cam-a": a, "cam-b": bad},
		OutDir: dir, OutputName: "unrecoverable.out.mp4", Ledger: ledger,
	})
	out := &CaseOutcome{Name: "unrecoverable", Result: first, Errors: first.Summary.ErrorCount()}
	if err == nil {
		out.Note = "a source missing a declared track was not rejected"
		return out, nil
	}
	blocked, reason := "none", "none"
	if first.Run != nil && first.Run.FirstBlocked != nil {
		blocked = first.Run.FirstBlocked.ID
		reason = first.Run.FirstBlocked.Reason
	}
	out.FirstBlocked = blocked
	out.BlockedReason = reason
	// Retry with the same broken source: the failure must reproduce rather than
	// be papered over.
	second, err2 := Execute(Request{
		Manifest: manifest, Paths: map[string]string{"cam-a": a, "cam-b": bad},
		OutDir: dir, OutputName: "unrecoverable.out.mp4", Ledger: ledger,
	})
	if err2 == nil {
		out.Note = "retry unexpectedly succeeded"
		return out, nil
	}
	after := "none"
	if second.Run != nil && second.Run.FirstBlocked != nil {
		after = second.Run.FirstBlocked.ID
	}
	reproduced := after == blocked
	out.Note = fmt.Sprintf("first blocked=%s reproduced=%t", blocked, reproduced)
	// A persistently blocked dependency is not a pass, and maps to status 3.
	out.NotRecovered = true
	if !reproduced {
		out.Errors++
	}
	return out, nil
}

func firstFault(s *report.Summary) *report.FaultRow {
	if s == nil || len(s.Faults) == 0 {
		return nil
	}
	return &s.Faults[0]
}

// ExitCodeFor maps a case outcome to the documented exit status. A case that
// behaved exactly as its scenario demands passes even when its result contains
// located input faults (the damaged case is expected to have them).
func ExitCodeFor(o *CaseOutcome) int {
	if o == nil || o.Result == nil {
		return ExitInputError
	}
	if o.Passed {
		return ExitOK
	}
	if o.NotRecovered {
		return ExitNotRecovered
	}
	if o.Result.Err != nil {
		if f := firstFault(o.Result.Summary); f != nil {
			switch report.Class(f.Class) {
			case report.ClassVerifyFailed, report.ClassOutputMismatch, report.ClassDependencyBlocked:
				return ExitNotRecovered
			}
		}
	}
	return ExitInputError
}

// normalPassed checks the documented healthy-case expectations.
func normalPassed(res *Result) bool {
	if res.Summary == nil || res.Verification == nil {
		return false
	}
	if res.Summary.ErrorCount() != 0 {
		return false
	}
	if len(res.Summary.Tracks) != fixture.NormalTrackCount {
		return false
	}
	if len(res.Summary.Samples) != fixture.NormalSampleCount {
		return false
	}
	for _, s := range res.Summary.Samples {
		if s.ByteDelta != 0 {
			return false
		}
	}
	if res.Verification.DurationErr.Cmp(clock.OneMicrosecond()) > 0 {
		return false
	}
	return true
}

// EnsureWorkDir creates a disposable working directory for the demo.
func EnsureWorkDir(base string) (string, error) {
	if base == "" {
		var err error
		base, err = os.MkdirTemp("", "mediacross-")
		if err != nil {
			return "", report.New(report.StageMux, report.ClassIO,
				"cannot create a working directory").Wrap(err)
		}
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", report.New(report.StageMux, report.ClassIO,
			"cannot create the working directory").Wrap(err)
	}
	return base, nil
}
