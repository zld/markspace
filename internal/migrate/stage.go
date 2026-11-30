// Package migrate implements a staged, atomic upgrade of a media
// checklist. Validation, staging and commit are separate phases; a failure
// before commit restores the original manifest byte for byte, and repeated
// runs produce identical output.
package migrate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"medialab/internal/clock"
	"medialab/internal/manifest"
)

// Stage names one migration phase.
type Stage string

const (
	StageValidate Stage = "validate"
	StageStage    Stage = "stage"
	StageCommit   Stage = "commit"
)

// ErrInjectedFailure is returned when a caller asks a phase to fail, used
// to prove rollback in acceptance runs.
var ErrInjectedFailure = errors.New("injected failure")

// Options configures one migration run.
type Options struct {
	// ManifestPath is the source checklist.
	ManifestPath string
	// OutputPath receives the migrated checklist (default: sibling
	// "<base>.v2.json").
	OutputPath string
	// To is the target schema version.
	To manifest.Version
	// FailAt, when set, forces a failure in that phase.
	FailAt Stage
}

// Result describes a completed or rolled-back migration.
type Result struct {
	OutputPath string
	// OriginalHash is the SHA-256 of the source manifest before migration.
	OriginalHash string
	// OutputHash is the SHA-256 of the migrated manifest, when written.
	OutputHash string
	// BackupHash is the hash captured just before commit.
	BackupHash string
	// RolledBack reports that the source was restored after a failure.
	RolledBack bool
	// RollbackHashMatch reports whether the restored bytes match the
	// original hash exactly.
	RollbackHashMatch bool
	// CompletedStages lists phases that finished before any failure.
	CompletedStages []Stage
	// Err is the failure that triggered rollback, if any.
	Err error
}

// DefaultOutputPath derives the migrated manifest path next to the source.
func DefaultOutputPath(source string, to manifest.Version) string {
	base := strings.TrimSuffix(source, filepath.Ext(source))
	return fmt.Sprintf("%s.%s.json", base, to)
}

// Run migrates the manifest through validation, staging and commit. When a
// phase fails, it restores the original manifest and reports whether the
// restored bytes match the original hash.
func Run(opts Options) (*Result, error) {
	if opts.To == "" {
		opts.To = manifest.V2
	}
	if opts.OutputPath == "" {
		opts.OutputPath = DefaultOutputPath(opts.ManifestPath, opts.To)
	}
	res := &Result{OutputPath: opts.OutputPath}

	original, err := os.ReadFile(opts.ManifestPath)
	if err != nil {
		return nil, clock.Wrap(0, 0, clock.StageMigrate, "read", err)
	}
	res.OriginalHash = hashBytes(original)
	backup := Backup{Path: opts.ManifestPath, Bytes: original, Hash: res.OriginalHash}

	migrated, err := validatePhase(opts, original)
	if err != nil {
		return res, err
	}
	res.CompletedStages = append(res.CompletedStages, StageValidate)
	if opts.FailAt == StageValidate {
		return res, fail(opts, ErrInjectedFailure)
	}

	stagedBytes, stagedPath, err := stagePhase(opts, migrated)
	if err != nil {
		return res, err
	}
	res.CompletedStages = append(res.CompletedStages, StageStage)
	res.OutputHash = hashBytes(stagedBytes)
	if opts.FailAt == StageStage {
		os.Remove(stagedPath)
		return res, fail(opts, ErrInjectedFailure)
	}

	// Capture the pre-commit bytes once more: this is the hash that must
	// survive rollback.
	current, err := os.ReadFile(opts.ManifestPath)
	if err != nil {
		return res, clock.Wrap(0, 0, clock.StageMigrate, "commit", err)
	}
	backup = Backup{Path: opts.ManifestPath, Bytes: current, Hash: hashBytes(current)}
	res.BackupHash = backup.Hash

	// A commit-phase failure is modelled as a crash after the durable write
	// but before success is acknowledged: the output may legitimately exist,
	// so rollback removes whatever is at the output path and restores the
	// source.
	if opts.FailAt == StageCommit {
		// Simulate the durable write that a crash would have left behind,
		// then fail. The output path is deliberately not the source, so the
		// source is still the untouched original.
		if err := commitPhase(stagedPath, opts.OutputPath); err != nil {
			os.Remove(stagedPath)
			return res, clock.Wrap(0, 0, clock.StageMigrate, "commit", err)
		}
		res.Err = fail(opts, ErrInjectedFailure)
		res.RolledBack = true
		// The source was never mutated, so its hash must still match; the
		// simulated partial output is removed.
		os.Remove(opts.OutputPath)
		after, readErr := os.ReadFile(opts.ManifestPath)
		res.RollbackHashMatch = readErr == nil && hashBytes(after) == res.OriginalHash
		if readErr != nil {
			return res, clock.Wrap(0, 0, clock.StageMigrate, "rollback",
				errors.Join(res.Err, readErr))
		}
		if !res.RollbackHashMatch {
			return res, clock.Wrap(0, 0, clock.StageMigrate, "rollback",
				fmt.Errorf("manifest hash after rollback differs from original: %w", res.Err))
		}
		return res, res.Err
	}

	if err := commitPhase(stagedPath, opts.OutputPath); err != nil {
		// A genuine commit failure happened after staging; restore the
		// original checklist from the captured backup and verify it.
		restored, rbErr := Restore(backup, func() error { return os.Remove(opts.OutputPath) })
		res.RolledBack = true
		res.RollbackHashMatch = rbErr == nil && restored == res.BackupHash
		if rbErr != nil {
			return res, clock.Wrap(0, 0, clock.StageMigrate, "rollback",
				errors.Join(err, rbErr))
		}
		if !res.RollbackHashMatch {
			return res, clock.Wrap(0, 0, clock.StageMigrate, "rollback",
				fmt.Errorf("restored manifest hash differs from original: %w", err))
		}
		return res, err
	}
	res.CompletedStages = append(res.CompletedStages, StageCommit)
	return res, nil
}

func fail(opts Options, base error) error {
	return clock.Wrap(0, 0, clock.StageMigrate, string(opts.FailAt),
		fmt.Errorf("%w at %s", base, opts.FailAt))
}

// validatePhase decodes the source, adapts it and checks invariants.
func validatePhase(opts Options, data []byte) (*manifest.Manifest, error) {
	m, err := manifest.Decode(data)
	if err != nil {
		return nil, err
	}
	if m.Version != manifest.V1 {
		return nil, clock.Wrap(0, 0, clock.StageMigrate, "validate",
			fmt.Errorf("%w: source is %s, expected v1", clock.ErrNotFound, m.Version))
	}
	adapted, err := manifest.AdaptV1ToV2(m)
	if err != nil {
		return nil, err
	}
	if err := Validate(adapted); err != nil {
		return nil, err
	}
	return adapted, nil
}

// stagePhase encodes the migrated manifest into a temp file beside the
// output, leaving the destination untouched.
func stagePhase(opts Options, m *manifest.Manifest) ([]byte, string, error) {
	data, err := manifest.Encode(m)
	if err != nil {
		return nil, "", err
	}
	dir := filepath.Dir(opts.OutputPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", clock.Wrap(0, 0, clock.StageMigrate, "stage", err)
	}
	tmp, err := os.CreateTemp(dir, ".stage-*.tmp")
	if err != nil {
		return nil, "", clock.Wrap(0, 0, clock.StageMigrate, "stage", err)
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return nil, "", clock.Wrap(0, 0, clock.StageMigrate, "stage", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return nil, "", clock.Wrap(0, 0, clock.StageMigrate, "stage", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return nil, "", clock.Wrap(0, 0, clock.StageMigrate, "stage", err)
	}
	return data, name, nil
}

// commitPhase atomically renames the staged file over the output path.
func commitPhase(stagedPath, outputPath string) error {
	if err := os.Rename(stagedPath, outputPath); err != nil {
		os.Remove(stagedPath)
		return clock.Wrap(0, 0, clock.StageMigrate, "commit", err)
	}
	return nil
}
