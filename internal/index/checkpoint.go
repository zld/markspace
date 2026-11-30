package index

import (
	"encoding/json"
	"os"

	merrors "rtrepair/internal/errors"
)

// checkpoint is the JSON sidecar committed atomically after each durable
// chunk. It never describes bytes that were not already fsynced.
type checkpoint struct {
	Version      int         `json:"version"`
	ChunkSize    int         `json:"chunk_size"`
	TotalEntries uint32      `json:"total_entries"`
	ContentHash  string      `json:"content_hash"`
	Chunks       []ChunkMeta `json:"chunks"`
}

const checkpointVersion = 1

// saveCheckpoint writes to a temp file, fsyncs it, then atomically renames it
// over the sidecar path so a crash never leaves a half-written checkpoint.
func (s *Store) saveCheckpoint() error {
	ck := checkpoint{
		Version:      checkpointVersion,
		ChunkSize:    s.chunkSize,
		TotalEntries: s.total,
		ContentHash:  s.contentHash,
		Chunks:       s.metas,
	}
	data, err := json.MarshalIndent(ck, "", "  ")
	if err != nil {
		return merrors.Wrap(merrors.StageIndex, merrors.ReasonCheckpoint, s.ckptPath, -1, "marshal checkpoint", err)
	}
	tmp := s.ckptPath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.ckptPath, -1, "create checkpoint temp", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.ckptPath, -1, "write checkpoint", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.ckptPath, -1, "sync checkpoint", err)
	}
	if err := f.Close(); err != nil {
		return merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.ckptPath, -1, "close checkpoint", err)
	}
	if err := os.Rename(tmp, s.ckptPath); err != nil {
		return merrors.Wrap(merrors.StageIndex, merrors.ReasonIO, s.ckptPath, -1, "rename checkpoint", err)
	}
	return nil
}

// loadCheckpoint reads a checkpoint sidecar. A missing sidecar means nothing
// was ever committed and is reported as a structured local failure.
func loadCheckpoint(path string) (*checkpoint, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, merrors.Wrap(merrors.StageIndex, merrors.ReasonCheckpoint, path, -1, "read checkpoint", err)
	}
	var ck checkpoint
	if err := json.Unmarshal(data, &ck); err != nil {
		return nil, merrors.Wrap(merrors.StageIndex, merrors.ReasonBadChecksum, path, -1, "parse checkpoint", err)
	}
	if ck.Version != checkpointVersion {
		return nil, merrors.New(merrors.StageIndex, merrors.ReasonBadChecksum, path, -1, "checkpoint version mismatch")
	}
	return &ck, nil
}
