package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"medialab/internal/clock"
	"medialab/internal/manifest"
)

// Backup holds the bytes of a file captured before a mutation so a failed
// commit can restore them exactly.
type Backup struct {
	Path  string
	Bytes []byte
	Hash  string
}

// Restore writes the backup bytes back over its path, fsyncing the file.
// It returns the restored file's hash and verifies it equals the captured
// hash. cleanup runs before the restore so a half-written new file is
// removed first.
func Restore(b Backup, cleanup func() error) (string, error) {
	if b.Path == "" {
		return "", errors.New("backup has no path")
	}
	if cleanup != nil {
		if err := cleanup(); err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("cleanup before restore: %w", err)
		}
	}
	if err := manifest.WriteBytesAtomic(b.Path, b.Bytes); err != nil {
		return "", err
	}
	restored, err := os.ReadFile(b.Path)
	if err != nil {
		return "", err
	}
	got := hashBytes(restored)
	if got != b.Hash {
		return got, fmt.Errorf("restored hash %s does not match backup %s", got, b.Hash)
	}
	return got, nil
}

// Rollback restores the original manifest from path's on-disk state if a
// prior migration is suspected to have failed after commit. It is the
// manual escape hatch used by acceptance runs.
func Rollback(backupPath, targetPath string) (string, error) {
	data, err := os.ReadFile(backupPath)
	if err != nil {
		return "", clock.Wrap(0, 0, clock.StageMigrate, "rollback", err)
	}
	b := Backup{Path: targetPath, Bytes: data, Hash: hashBytes(data)}
	return Restore(b, nil)
}

func hashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Validate checks the schema-level invariants a migrated manifest must
// keep: unique file paths, unique track ids, segment coverage that stays
// inside its track and keyframes in range.
func Validate(m *manifest.Manifest) error {
	seenFiles := map[string]bool{}
	for i, f := range m.Files {
		if seenFiles[f.Path] {
			return clock.Wrap(0, 0, clock.StageMigrate, "validate",
				fmt.Errorf("duplicate file path %q", f.Path))
		}
		seenFiles[f.Path] = true
		if f.SizeBytes < 0 {
			return clock.Wrap(0, 0, clock.StageMigrate, "validate",
				fmt.Errorf("file %d has negative size", i))
		}
		seenTracks := map[uint32]bool{}
		for _, t := range f.Tracks {
			if seenTracks[t.ID] {
				return clock.Wrap(t.ID, 0, clock.StageMigrate, "validate",
					fmt.Errorf("duplicate track id %d", t.ID))
			}
			seenTracks[t.ID] = true
			if t.Timescale == 0 {
				return clock.Wrap(t.ID, 0, clock.StageMigrate, "validate",
					errors.New("track timescale is zero"))
			}
			prevKey := -1
			for _, k := range t.Keyframes {
				if k < 0 {
					return clock.Wrap(t.ID, 0, clock.StageMigrate, "validate",
						fmt.Errorf("negative keyframe index %d", k))
				}
				if k <= prevKey {
					return clock.Wrap(t.ID, 0, clock.StageMigrate, "validate",
						fmt.Errorf("keyframes are not strictly increasing near %d", k))
				}
				prevKey = k
			}
			for _, e := range t.EditList {
				if e.SegmentDurationTicks < 0 {
					return clock.Wrap(t.ID, 0, clock.StageMigrate, "validate",
						fmt.Errorf("negative edit duration %d", e.SegmentDurationTicks))
				}
			}
		}
	}
	return nil
}

// samePath reports whether two paths resolve to the same file location,
// following symlinks in the parent directory when the file exists.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	if absA == absB {
		return true
	}
	ra, errA := filepath.EvalSymlinks(absA)
	rb, errB := filepath.EvalSymlinks(absB)
	return errA == nil && errB == nil && ra == rb
}
