// Package app wires the scan, index, bundle, transaction and report
// subsystems into the reusable demo pipeline driven by cmd/medialint.
package app

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"medialint/internal/bundle"
	"medialint/internal/fixture"
	"medialint/internal/index"
	"medialint/internal/model"
	"medialint/internal/report"
	"medialint/internal/scan"
	"medialint/internal/txn"
)

// DemoOptions configures a demo run.
type DemoOptions struct {
	Seed    int64
	Recover bool
	// Dir overrides the transaction directory; empty uses a temp dir.
	Dir string
	// FaultTamperJournal corrupts the staged journal before recovery, to
	// demonstrate that a journal/output mismatch is refused with exit code 2.
	// It exists for tests and for exercising the failure path on demand.
	FaultTamperJournal bool
	Stdout             io.Writer
	Stderr             io.Writer
}

// Demo runs the full pipeline and writes the report. The returned int is the
// process exit code (0 ok, 1 media anomalies, 2 validation failure).
func Demo(opts DemoOptions) (int, error) {
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	cases, err := fixture.Generate(opts.Seed)
	if err != nil {
		return 2, fmt.Errorf("generate fixtures: %w", err)
	}

	dir := opts.Dir
	if dir == "" {
		dir, err = os.MkdirTemp("", "medialint-demo-*")
		if err != nil {
			return 2, err
		}
		defer os.RemoveAll(dir)
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		return 2, err
	}

	rep := report.Report{Seed: opts.Seed}
	for _, c := range cases {
		s, err := processCase(c, dir, opts)
		if err != nil {
			// A per-sample failure (I/O, journal refusal, recovery mismatch)
			// is a validation failure and must force exit code 2, never be
			// silently downgraded to a media anomaly.
			rep.Failures = append(rep.Failures, fmt.Sprintf("%s: %v", c.Name, err))
			if s.Name == "" {
				s.Name, s.Kind = c.Name, c.Kind
			}
		}
		rep.Samples = append(rep.Samples, s)
	}
	report.SortSamples(rep.Samples)

	if err := rep.Write(opts.Stdout); err != nil {
		return 2, err
	}
	return rep.ExitCode(), nil
}

// processCase scans, validates, and (for the recovery case) runs the
// transaction, producing one report sample.
func processCase(c fixture.Case, dir string, opts DemoOptions) (report.Sample, error) {
	recover := opts.Recover
	sc := scan.Scan(c.Video, scan.Config{Codec: c.Codec})

	sample := report.Sample{
		Name:         c.Name,
		Kind:         c.Kind,
		ExpectedNote: c.Note,
		InputDigest:  txn.SHA256(c.Video),
		Size:         int64(len(c.Video)),
		Codec:        string(c.Codec),
		Timebase:     fixture.Timebase,
		Findings:     append([]*model.Error(nil), sc.Findings...),
	}

	// Index validation against the scan.
	if !hasLimitFailure(sc) {
		idxOpts := index.Options{RequireKeyframeStart: c.Variant == fixture.VariantNormal}
		ir := index.Validate(c.Index, sc, idxOpts)
		ir.Findings = append(ir.Findings, index.ValidateSourceSequence(c.Index.Entries)...)
		sample.Findings = append(sample.Findings, ir.Findings...)
		if c.Variant == fixture.VariantNormal && len(ir.Affected) > 0 {
			// A healthy fixture must not report affected ranges.
			sample.Findings = append(sample.Findings, model.NewError(model.CodeIndexMissing, "index", "self-check").
				WithDetail("healthy fixture produced %d affected ranges", len(ir.Affected)))
		}
	}

	// Delivery-cue validation.
	br, err := bundle.Validate(c.Bundle)
	if err != nil {
		return sample, fmt.Errorf("bundle: %w", err)
	}
	sample.Findings = append(sample.Findings, br.Findings...)

	// Transaction demo for the interrupted-commit fixture.
	if c.Interrupt != nil {
		// A fixed per-sample directory makes the run reproducible. It is
		// cleared first so a directory left by a previous run never leaks a
		// committed journal into this one.
		runDir := filepath.Join(dir, c.Name)
		if err := os.RemoveAll(runDir); err != nil {
			return sample, err
		}
		if recover {
			// Crash-then-recover: stage, stop after commit-begin, recover,
			// verify the committed interval, then prove a rerun is a no-op.
			rec, err := runInterrupted(c, runDir, opts.FaultTamperJournal)
			if err != nil {
				return sample, err
			}
			sample.Findings = append(sample.Findings, rec.Findings...)
			sample.Recovered = rec.Recovered
			sample.CommittedDigest = rec.Committed
			if err := verifyRerun(runDir); err != nil {
				return sample, err
			}
		} else {
			// Without --recover, inspect whether a pending journal exists and
			// report it, but do not fabricate one.
			rec, err := inspectOnly(c, runDir)
			if err != nil {
				return sample, err
			}
			sample.Findings = append(sample.Findings, rec.Findings...)
		}
	}

	model.SortErrors(sample.Findings)
	return sample, nil
}

func hasLimitFailure(sc scan.Result) bool {
	for _, e := range sc.Findings {
		if e.Code == model.CodeScanLimitExceeded {
			return true
		}
	}
	return false
}

// recoveryOutcome is the result of the interrupted-transaction demo.
type recoveryOutcome struct {
	Findings  []*model.Error
	Recovered []model.ByteRange
	Committed string
}

// runInterrupted derives the affected ranges from the cases's own scan,
// stages a repair from the pristine source, crashes before the marker,
// recovers, and verifies the committed bytes equal the source at every range.
func runInterrupted(c fixture.Case, dir string, tamper bool) (recoveryOutcome, error) {
	var out recoveryOutcome
	plan := c.Interrupt

	sc := scan.Scan(c.Video, scan.Config{Codec: c.Codec})
	ranges := affectedRanges(c, sc)
	if len(ranges) == 0 {
		return out, fmt.Errorf("recovery sample has no affected range to rebuild")
	}

	store, err := txn.NewStore(dir)
	if err != nil {
		return out, err
	}
	if err := store.WriteInput(c.Video); err != nil {
		return out, err
	}

	var plans []txn.RangePlan
	for i, br := range ranges {
		if c.RepairSource == nil || br.End > int64(len(c.RepairSource)) {
			return out, fmt.Errorf("repair source does not cover %s", br)
		}
		rebuilt := append([]byte(nil), c.RepairSource[br.Start:br.End]...)
		plans = append(plans, txn.RangePlan{
			Ordinal:    i,
			Bytes:      br,
			RebuiltSHA: txn.SHA256(rebuilt),
			Rebuild:    rebuilt,
		})
	}
	j, findings, err := txn.Begin(store, c.Video, plan.Timebase, plans)
	if err != nil {
		return out, fmt.Errorf("begin: %w (%v)", err, findings)
	}
	for i := range plans {
		if err := txn.Stage(j, store, plans[i], plans[i].Rebuild); err != nil {
			j.Close()
			return out, err
		}
	}
	// Crash right after commit-begin, before the marker is written.
	if _, err := txn.CommitBegin(j, store); err != nil {
		j.Close()
		return out, err
	}
	j.Close()

	if tamper {
		// Flip one byte of the journal so its hash chain no longer verifies.
		if err := tamperJournal(store.JournalPath()); err != nil {
			return out, err
		}
	}

	// Recover from the crash.
	rec, err := txn.Recover(store)
	if err != nil {
		return out, err
	}
	out.Findings = append(out.Findings, rec.Findings...)
	out.Recovered = rec.RebuiltRanges
	out.Committed = rec.CommittedDigest

	if rec.Action != "commit" {
		// A recovery that refuses or rolls back instead of committing is a
		// transaction validation failure (exit code 2), not a media anomaly.
		return out, fmt.Errorf("recovery action %q, want commit: %v", rec.Action, rec.Findings)
	}
	// Verify the committed work file matches the repair source at every range
	// and is untouched everywhere else.
	work, err := store.WorkBytes()
	if err != nil {
		return out, err
	}
	for _, p := range plans {
		got, err := txn.SHA256Range(work, p.Bytes)
		if err != nil {
			return out, err
		}
		if got != p.RebuiltSHA {
			out.Findings = append(out.Findings, model.NewError(model.CodeTxnJournalMismatch, "txn", c.Name).
				WithBytes(p.Bytes).WithFailByte(p.Bytes.Start).
				WithDetail("committed range hashes to %s, plan expected %s", got, p.RebuiltSHA))
		}
	}
	if err := txn.VerifyCommitted(store); err != nil {
		out.Findings = append(out.Findings, model.NewError(model.CodeTxnJournalMismatch, "txn", c.Name).
			WithDetail("commit verification failed: %v", err))
	}
	return out, nil
}

// affectedRanges collects the error-level byte ranges a case's scan and index
// validation report, widened to whole units. It is what a repair must rebuild.
func affectedRanges(c fixture.Case, sc scan.Result) []model.ByteRange {
	var out []model.ByteRange
	for _, e := range sc.Findings {
		if e.Bytes != nil && e.Severity >= model.SeverityError {
			out = append(out, *e.Bytes)
		}
	}
	// Also include ranges from the index validator against the pristine index.
	ir := index.Validate(c.Index, sc, index.Options{AllowMissing: true})
	out = append(out, ir.Affected...)
	return model.MergeByteRanges(out)
}

// tamperJournal flips a byte inside the last record's digest field.
func tamperJournal(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	idx := bytes.LastIndex(raw, []byte("|"))
	if idx < 0 || idx == len(raw)-1 {
		return fmt.Errorf("journal has no trailing digest")
	}
	raw[idx-1] ^= 0x01
	return os.WriteFile(path, raw, 0o644)
}

// inspectOnly reports on a transaction directory without running recovery.
func inspectOnly(c fixture.Case, dir string) (recoveryOutcome, error) {
	var out recoveryOutcome
	store, err := txn.NewStore(dir)
	if err != nil {
		return out, err
	}
	rec, err := txn.Recover(store)
	if err != nil {
		return out, err
	}
	if rec.Action == "noop" {
		out.Findings = append(out.Findings, model.NewError(model.CodeTxnNoPending, "txn", c.Name).
			WithDetail("no pending transaction; rerun with --recover to demonstrate recovery"))
	}
	return out, nil
}

// verifyRerun proves that recovery is a no-op once committed, i.e. the run
// never double-commits.
func verifyRerun(dir string) error {
	store, err := txn.NewStore(dir)
	if err != nil {
		return err
	}
	rec, err := txn.Recover(store)
	if err != nil {
		return err
	}
	if rec.Action != "noop" {
		return fmt.Errorf("rerun recovery action=%q, want noop", rec.Action)
	}
	return txn.VerifyCommitted(store)
}

// ExitCode documents the mapping used by the CLI.
func ExitCode(hasAnomaly, validationFailed bool) int {
	if validationFailed {
		return 2
	}
	if hasAnomaly {
		return 1
	}
	return 0
}
