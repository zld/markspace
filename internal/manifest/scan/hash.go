// Package scan builds and persists content-addressed indexes of local
// HLS/DASH inputs. Every referenced file is hashed with a streaming
// SHA-256, so same-path replacements are detected by digest even when the
// file size does not change.
package scan

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"

	"archive-lab/internal/media"
)

// Default safety limits. A single segment above MaxSegmentBytes or a whole
// scan above MaxTotalBytes is rejected instead of exhausting disk/memory.
const (
	MaxSegmentBytes int64 = 32 << 20  // 32 MiB per segment
	MaxTotalBytes   int64 = 512 << 20 // 512 MiB per scan
	hashBufSize           = 64 << 10
)

// Limits overrides the default scan caps. Zero values fall back to defaults.
type Limits struct {
	MaxSegmentBytes int64
	MaxTotalBytes   int64
}

func (l Limits) segmentCap() int64 {
	if l.MaxSegmentBytes > 0 {
		return l.MaxSegmentBytes
	}
	return MaxSegmentBytes
}

func (l Limits) totalCap() int64 {
	if l.MaxTotalBytes > 0 {
		return l.MaxTotalBytes
	}
	return MaxTotalBytes
}

// FileInfo is the digest record of one scanned file.
type FileInfo struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// HashFile streams one file and returns its size and lowercase hex SHA-256.
// Files larger than the per-file cap are rejected with a locatable error
// that includes the path and the byte offset where the cap was hit. A
// non-positive cap selects the default MaxSegmentBytes.
func HashFile(path string, cap int64) (FileInfo, error) {
	if cap <= 0 {
		cap = MaxSegmentBytes
	}
	f, err := os.Open(path)
	if err != nil {
		return FileInfo{}, media.Locate("scan", media.Location{Path: path}, err, "open")
	}
	defer f.Close()

	h := sha256.New()
	buf := make([]byte, hashBufSize)
	var size int64
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			size += int64(n)
			if size > cap {
				return FileInfo{}, media.Locate("scan",
					media.Location{Path: path, ByteOffset: size},
					media.ErrInvalidDuration, "file exceeds per-file size cap")
			}
			h.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return FileInfo{}, media.Locate("scan",
				media.Location{Path: path, ByteOffset: size}, readErr, "read")
		}
	}
	if size == 0 {
		return FileInfo{}, media.Locate("scan", media.Location{Path: path},
			media.ErrInvalidDuration, "empty file")
	}
	return FileInfo{Path: path, Size: size, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// aggregateDigest folds the manifest record and every file record into one
// deterministic input digest. Records are expected to be pre-sorted by
// path; the manifest is always first and tagged separately.
func aggregateDigest(manifest FileInfo, files []FileInfo) string {
	h := sha256.New()
	writeRecord := h
	writeRecord.Write([]byte("manifest\x00"))
	writeRecord.Write([]byte(manifest.Path))
	writeRecord.Write([]byte{0})
	writeRecord.Write([]byte(manifest.SHA256))
	writeRecord.Write([]byte{'\n'})
	for _, f := range files {
		writeRecord.Write([]byte("file\x00"))
		writeRecord.Write([]byte(f.Path))
		writeRecord.Write([]byte{0})
		var sizeBytes [8]byte
		for i := 0; i < 8; i++ {
			sizeBytes[7-i] = byte(f.Size >> (8 * i))
		}
		writeRecord.Write(sizeBytes[:])
		writeRecord.Write([]byte{0})
		writeRecord.Write([]byte(f.SHA256))
		writeRecord.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}
