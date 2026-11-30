// Package archive writes content-addressed block archives, a JSON
// manifest and an ISO BMFF receipt, and can safely resume an
// interrupted run. Every block lands through a temp file plus an
// atomic rename only after its hash has been verified, so the manifest
// never points at a half-written block.
package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Stable error codes for archive operations.
const (
	ErrBlockCorrupt   = "ARCHIVE_BLOCK_CORRUPT"
	ErrBlockMissing   = "ARCHIVE_BLOCK_MISSING"
	ErrReceiptMissing = "ARCHIVE_RECEIPT_MISSING"
	ErrReceiptDigest  = "ARCHIVE_RECEIPT_DIGEST_MISMATCH"
	ErrManifest       = "ARCHIVE_MANIFEST_INVALID"
	ErrCheckpoint     = "ARCHIVE_CHECKPOINT_INVALID"
)

// Submission statuses recorded per block.
const (
	StatusCommitted = "committed"
	StatusCorrupt   = "corrupt"
	StatusPending   = "pending"
)

// ManifestName / CheckpointName / ReceiptName are the fixed file names
// inside an archive working directory.
const (
	ManifestName   = "manifest.json"
	CheckpointName = "checkpoint.json"
	ReceiptName    = "receipt.m4s"
	BlocksDir      = "blocks"
)

// BlockEntry is one manifest row.
type BlockEntry struct {
	Index         int    `json:"index"`
	SHA256        string `json:"sha256"`
	StartSample   int64  `json:"start_sample"`
	EndSample     int64  `json:"end_sample"`
	SourceOffset  int64  `json:"source_offset"`
	SourceLength  int64  `json:"source_length"`
	ArchiveOffset int64  `json:"archive_offset"`
	ArchiveLength int64  `json:"archive_length"`
	Status        string `json:"status"`
	// FailureCode / FailureOffset give the stable error location for
	// corrupt or otherwise rejected blocks.
	FailureCode   string `json:"failure_code,omitempty"`
	FailureOffset int64  `json:"failure_offset,omitempty"`
}

// Format describes the PCM layout the archive was built from.
type Format struct {
	SampleRate    uint32 `json:"sample_rate"`
	Channels      uint16 `json:"channels"`
	BitsPerSample uint16 `json:"bits_per_sample"`
	FrameSize     int    `json:"frame_size"`
}

// Manifest is the durable, JSON-serialised archive index.
type Manifest struct {
	Version     int          `json:"version"`
	SampleID    string       `json:"sample_id"`
	Format      Format       `json:"format"`
	TotalFrames int64        `json:"total_frames"`
	BlockFrames int64        `json:"block_frames"`
	Blocks      []BlockEntry `json:"blocks"`
	// ManifestSHA256 is populated on write and verified on recovery.
	ManifestSHA256 string `json:"manifest_sha256,omitempty"`
}

// CurrentManifestVersion is the only supported schema revision.
const CurrentManifestVersion = 1

func dirFor(workDir string) string { return filepath.Join(workDir, BlocksDir) }

// EnsureLayout creates the working and block directories.
func EnsureLayout(workDir string) error {
	if err := os.MkdirAll(dirFor(workDir), 0o755); err != nil {
		return err
	}
	return nil
}

// BlockPath returns the content-addressed path of a committed block.
func BlockPath(workDir, digest string) string {
	return filepath.Join(dirFor(workDir), digest+".blk")
}

// WriteBlock stages payload into a temp file, verifies its SHA-256
// against the expected digest and only then atomically renames it into
// place. A block already present with the same digest is reused
// without rewriting, which keeps resumes idempotent.
func WriteBlock(workDir, digest string, payload []byte) (string, int64, error) {
	if err := EnsureLayout(workDir); err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256(payload)
	got := hex.EncodeToString(sum[:])
	if got != digest {
		return "", 0, &BlockError{Code: ErrBlockCorrupt, Message: "payload digest mismatch before commit"}
	}
	final := BlockPath(workDir, digest)
	if info, err := os.Stat(final); err == nil {
		return final, info.Size(), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", 0, err
	}
	tmp, err := os.CreateTemp(dirFor(workDir), ".staging-*.tmp")
	if err != nil {
		return "", 0, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if _, err := tmp.Write(payload); err != nil {
		tmp.Close()
		return "", 0, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", 0, err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, err
	}
	if err := os.Rename(tmpName, final); err != nil {
		return "", 0, err
	}
	info, err := os.Stat(final)
	if err != nil {
		return "", 0, err
	}
	return final, info.Size(), nil
}

// WriteManifest serialises the manifest, embeds a self-hash over the
// canonical JSON without the hash field, and atomically replaces the
// on-disk file.
func WriteManifest(workDir string, m *Manifest) error {
	m.Version = CurrentManifestVersion
	canonical, err := json.Marshal(m)
	if err != nil {
		return &BlockError{Code: ErrManifest, Message: err.Error()}
	}
	sum := sha256.Sum256(canonical)
	m.ManifestSHA256 = hex.EncodeToString(sum[:])
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	final := filepath.Join(workDir, ManifestName)
	return atomicWrite(final, raw)
}

// ReadManifest loads and self-verifies a manifest.
func ReadManifest(workDir string) (*Manifest, error) {
	raw, err := os.ReadFile(filepath.Join(workDir, ManifestName))
	if err != nil {
		return nil, err
	}
	m := &Manifest{}
	if err := json.Unmarshal(raw, m); err != nil {
		return nil, &BlockError{Code: ErrManifest, Message: err.Error()}
	}
	if m.Version != CurrentManifestVersion {
		return nil, &BlockError{Code: ErrManifest, Message: fmt.Sprintf("unsupported version %d", m.Version)}
	}
	stored := m.ManifestSHA256
	m.ManifestSHA256 = ""
	canonical, err := json.Marshal(m)
	if err != nil {
		return nil, &BlockError{Code: ErrManifest, Message: err.Error()}
	}
	sum := sha256.Sum256(canonical)
	if hex.EncodeToString(sum[:]) != stored {
		return nil, &BlockError{Code: ErrManifest, Message: "manifest self-hash mismatch"}
	}
	m.ManifestSHA256 = stored
	return m, nil
}

// BlockError is an archive error with a stable code and byte offset.
type BlockError struct {
	Code    string
	Offset  int64
	Message string
}

func (e *BlockError) Error() string {
	return fmt.Sprintf("%s at offset %d: %s", e.Code, e.Offset, e.Message)
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func atomicWrite(path string, raw []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".atomic-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
