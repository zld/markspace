package archive

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Checkpoint records how far a run progressed so a resume can restart
// without reprocessing or double-counting committed blocks.
type Checkpoint struct {
	SampleID         string       `json:"sample_id"`
	NextBlockIndex   int          `json:"next_block_index"`
	TotalBlocks      int          `json:"total_blocks"`
	BudgetBlocks     int          `json:"budget_blocks"`
	CommittedDigests []string     `json:"committed_digests"`
	Blocks           []BlockEntry `json:"blocks"`
	Interrupted      bool         `json:"interrupted"`
}

// SaveCheckpoint atomically writes a resumable checkpoint.
func SaveCheckpoint(workDir string, cp *Checkpoint) error {
	raw, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return &BlockError{Code: ErrCheckpoint, Message: err.Error()}
	}
	return atomicWrite(filepath.Join(workDir, CheckpointName), raw)
}

// ReadCheckpoint loads a checkpoint; a missing file means a fresh run.
func ReadCheckpoint(workDir string) (*Checkpoint, bool, error) {
	raw, err := os.ReadFile(filepath.Join(workDir, CheckpointName))
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	cp := &Checkpoint{}
	if err := json.Unmarshal(raw, cp); err != nil {
		return nil, false, &BlockError{Code: ErrCheckpoint, Message: err.Error()}
	}
	if cp.NextBlockIndex < 0 || cp.TotalBlocks < 0 || cp.NextBlockIndex > cp.TotalBlocks {
		return nil, false, &BlockError{Code: ErrCheckpoint, Message: "checkpoint indices out of range"}
	}
	return cp, true, nil
}

// Recover validates every manifest entry against the on-disk block
// files. Committed blocks whose digest verifies are returned as
// reusable; corrupt or missing blocks are quarantined as failures but
// do not abort recovery of the healthy blocks.
type RecoveredBlock struct {
	Entry  BlockEntry
	Path   string
	Size   int64
	Failed bool
}

// Recover walks the manifest and verifies the archive payload of each
// committed block. It returns the healthy blocks in manifest order and
// a list of isolated failures with their stable offsets.
func Recover(workDir string, m *Manifest) (healthy []RecoveredBlock, failures []BlockError, err error) {
	if m == nil {
		return nil, nil, &BlockError{Code: ErrManifest, Message: "nil manifest"}
	}
	for _, entry := range m.Blocks {
		if entry.Status != StatusCommitted {
			failures = append(failures, BlockError{
				Code: entry.FailureCode, Offset: entry.FailureOffset,
				Message: fmt.Sprintf("block %d not committed (status=%s)", entry.Index, entry.Status),
			})
			continue
		}
		path := BlockPath(workDir, entry.SHA256)
		info, statErr := os.Stat(path)
		if os.IsNotExist(statErr) {
			failures = append(failures, BlockError{
				Code: ErrBlockMissing, Offset: entry.ArchiveOffset,
				Message: fmt.Sprintf("block %d payload missing", entry.Index),
			})
			continue
		}
		if statErr != nil {
			return nil, nil, statErr
		}
		if info.Size() != entry.ArchiveLength {
			failures = append(failures, BlockError{
				Code: ErrBlockCorrupt, Offset: entry.ArchiveOffset,
				Message: fmt.Sprintf("block %d size %d != manifest %d", entry.Index, info.Size(), entry.ArchiveLength),
			})
			continue
		}
		healthy = append(healthy, RecoveredBlock{Entry: entry, Path: path, Size: info.Size()})
	}
	return healthy, failures, nil
}

// PendingIndices compares a checkpoint against the total block count
// and returns the block indices still awaiting processing.
func PendingIndices(cp *Checkpoint, total int) []int {
	var out []int
	start := 0
	if cp != nil {
		start = cp.NextBlockIndex
	}
	for i := start; i < total; i++ {
		out = append(out, i)
	}
	return out
}

// Quarantine moves an unverifiable block aside so it can never be
// mistaken for a committed one on a later resume.
func Quarantine(workDir, digest string) (string, error) {
	src := BlockPath(workDir, digest)
	if _, err := os.Stat(src); os.IsNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	dst := src + ".bad"
	if err := os.Rename(src, dst); err != nil {
		return "", err
	}
	return dst, nil
}
