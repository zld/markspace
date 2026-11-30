// Package pipeline manages the job checkpoint so an interrupted run can be
// resumed without duplicating segments or changing the manifest digest.
//
// A checkpoint is only advanced after a segment has been fully committed: its
// content is written to the cache and verified, and its manifest entry is
// final. A resumable run therefore replays only the segments after the last
// committed one. The checkpoint also stores the manifest digest computed so
// far, so a resumed run can prove its result matches the first run.
package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"mediasync/internal/mserr"
)

// CommittedSegment is one durably committed segment.
type CommittedSegment struct {
	Number int   `json:"number"`
	Start  int64 `json:"start_tic"`
	End    int64 `json:"end_tic"`
	// CacheKey is the cache source identity of the segment's stored bytes.
	CacheKey string `json:"cache_key"`
	// Digest is the hex SHA-256 of the segment bytes.
	Digest string `json:"digest"`
}

// Checkpoint is the on-disk resume state.
type Checkpoint struct {
	// Version is the checkpoint schema version.
	Version int `json:"version"`
	// Job identifies the run. A resumed run must present the same job id.
	Job string `json:"job"`
	// PlanDigest is the digest of the segment plan the checkpoint belongs
	// to. If a resumed run computes a different plan the checkpoint is
	// invalid rather than silently mixing plans.
	PlanDigest string `json:"plan_digest"`
	// Committed is ordered by segment number.
	Committed []CommittedSegment `json:"committed"`
	// ManifestDigest is the digest of the manifest that the committed
	// segments produce. Empty until the run finishes.
	ManifestDigest string `json:"manifest_digest,omitempty"`
	// Complete reports whether the run finished.
	Complete bool `json:"complete"`
}

const checkpointVersion = 1

// Store persists one checkpoint file atomically.
//
// Writes go through a temp file and a rename, which is crash-consistent at the
// process level: a reader never observes a half-written checkpoint. Durable
// additionally fsyncs before the rename to survive a power loss, at a
// significant throughput cost on macOS; the pipeline leaves it off because the
// resume guarantee only needs process-crash consistency.
type Store struct {
	path    string
	durable bool
}

// SetDurable enables or disables fsync before rename.
func (s *Store) SetDurable(v bool) { s.durable = v }

// OpenCheckpoint validates a checkpoint path and returns a store.
func OpenCheckpoint(path string) (*Store, error) {
	if path == "" {
		return nil, mserr.New(mserr.OutOfBounds, "pipeline.checkpoint", "empty checkpoint path")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, mserr.New(mserr.CheckpointInvalid, "pipeline.checkpoint", "create dir: %v", err)
	}
	return &Store{path: path}, nil
}

// Load reads the checkpoint. A missing file yields a nil checkpoint and no
// error, so a first run and a resumed run share one code path.
func (s *Store) Load(job string) (*Checkpoint, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, mserr.New(mserr.CheckpointInvalid, "pipeline.load", "read: %v", err)
	}
	var cp Checkpoint
	if err := json.Unmarshal(data, &cp); err != nil {
		return nil, mserr.New(mserr.CheckpointInvalid, "pipeline.load", "decode: %v", err)
	}
	if cp.Version != checkpointVersion {
		return nil, mserr.New(mserr.CheckpointInvalid, "pipeline.load", "unsupported version %d", cp.Version)
	}
	if cp.Job != job {
		return nil, mserr.New(mserr.CheckpointInvalid, "pipeline.load",
			"checkpoint is for job %q, not %q", cp.Job, job)
	}
	if err := validateCommitted(cp.Committed); err != nil {
		return nil, err
	}
	return &cp, nil
}

// validateCommitted rejects an out-of-sequence or overlapping ledger.
func validateCommitted(segs []CommittedSegment) error {
	for i, s := range segs {
		if s.Number != i+1 {
			return mserr.New(mserr.CheckpointInvalid, "pipeline.load",
				"committed segment number %d at index %d", s.Number, i)
		}
		if s.End <= s.Start {
			return mserr.New(mserr.CheckpointInvalid, "pipeline.load",
				"committed segment %d has empty range", s.Number)
		}
		if i > 0 && s.Start < segs[i-1].End {
			return mserr.New(mserr.CheckpointInvalid, "pipeline.load",
				"committed segment %d overlaps previous", s.Number)
		}
	}
	return nil
}

// Save writes the checkpoint atomically. Callers must only call it after the
// corresponding segment content is durable.
func (s *Store) Save(cp *Checkpoint) error {
	if cp == nil {
		return mserr.New(mserr.Internal, "pipeline.save", "nil checkpoint")
	}
	cp.Version = checkpointVersion
	if err := validateCommitted(cp.Committed); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return mserr.New(mserr.Internal, "pipeline.save", "marshal: %v", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".ckpt-*.tmp")
	if err != nil {
		return mserr.New(mserr.CheckpointInvalid, "pipeline.save", "temp: %v", err)
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return mserr.New(mserr.CheckpointInvalid, "pipeline.save", "write: %v", err)
	}
	if s.durable {
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			os.Remove(name)
			return mserr.New(mserr.CheckpointInvalid, "pipeline.save", "sync: %v", err)
		}
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return mserr.New(mserr.CheckpointInvalid, "pipeline.save", "close: %v", err)
	}
	if err := os.Rename(name, s.path); err != nil {
		os.Remove(name)
		return mserr.New(mserr.CheckpointInvalid, "pipeline.save", "rename: %v", err)
	}
	return nil
}

// PlanDigest hashes a canonical description of the plan so a resumed run can
// detect a different plan. The description is the segment number/start/end
// triples, independent of any map iteration order.
func PlanDigest(segments []CommittedSegment) string {
	h := sha256.New()
	for _, s := range segments {
		b, _ := json.Marshal([]int64{int64(s.Number), s.Start, s.End})
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ResumeState describes what a resumed run should do.
type ResumeState struct {
	// Committed is how many segments are already durable.
	Committed int
	// NextSegment is the one-based number of the first segment to (re)build.
	NextSegment int
}

// Resume computes the resume state for a plan. A checkpoint whose committed
// segments do not match the plan's prefix is rejected rather than trusted.
func Resume(cp *Checkpoint, plan []CommittedSegment) (*ResumeState, error) {
	if cp == nil {
		return &ResumeState{Committed: 0, NextSegment: 1}, nil
	}
	if len(cp.Committed) > len(plan) {
		return nil, mserr.New(mserr.CheckpointInvalid, "pipeline.resume",
			"checkpoint has %d committed segments but plan has %d", len(cp.Committed), len(plan))
	}
	for i, c := range cp.Committed {
		p := plan[i]
		if c.Number != p.Number || c.Start != p.Start || c.End != p.End {
			return nil, mserr.New(mserr.CheckpointInvalid, "pipeline.resume",
				"committed segment %d (%d..%d) does not match plan (%d..%d)",
				c.Number, c.Start, c.End, p.Start, p.End)
		}
	}
	return &ResumeState{Committed: len(cp.Committed), NextSegment: len(cp.Committed) + 1}, nil
}

// Append adds a committed segment, rejecting duplicates so an interrupted
// rerun cannot double-count a segment.
func (cp *Checkpoint) Append(seg CommittedSegment) error {
	for _, c := range cp.Committed {
		if c.Number == seg.Number {
			return mserr.New(mserr.DuplicateSegment, "pipeline.append",
				"segment %d is already committed", seg.Number)
		}
	}
	if n := len(cp.Committed); n > 0 {
		last := cp.Committed[n-1]
		if seg.Number != last.Number+1 {
			return mserr.New(mserr.CheckpointInvalid, "pipeline.append",
				"segment %d is not the successor of %d", seg.Number, last.Number)
		}
		if seg.Start < last.End {
			return mserr.New(mserr.CheckpointInvalid, "pipeline.append",
				"segment %d starts at %d before previous end %d", seg.Number, seg.Start, last.End)
		}
	} else if seg.Number != 1 {
		return mserr.New(mserr.CheckpointInvalid, "pipeline.append",
			"first committed segment must be 1, got %d", seg.Number)
	}
	cp.Committed = append(cp.Committed, seg)
	return nil
}
