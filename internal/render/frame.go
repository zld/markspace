// Package render exports deterministic off-screen frame sequences. Every
// frame carries its tick, source track and the input digest; the pixel
// format is fixed and each frame is hashed with SHA-256.
package render

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"mediapack/internal/model"
	"mediapack/internal/timeline"
)

// Fixed off-screen pixel format and geometry.
const (
	Width         = 320
	Height        = 180
	BytesPerPixel = 4
	PixelFormat   = "RGBA8888"
)

// FrameBytes is the size of one frame in bytes.
const FrameBytes = Width * Height * BytesPerPixel

// FrameMeta records one exported frame.
type FrameMeta struct {
	Seq     uint32 `json:"seq"`
	Tick    uint64 `json:"tick"`
	TrackID uint32 `json:"trackID"`
	SHA256  string `json:"sha256"`
}

// Pixels renders the deterministic pixel content of one frame. The content
// is a pure function of the seed, the input digest and the frame's
// position in the composition, so re-runs reproduce identical hashes.
func Pixels(seed uint64, inputDigest string, f timeline.FrameRef) []byte {
	key := sha256.Sum256([]byte(fmt.Sprintf("frame/%d/%s/%d/%d/%d",
		seed, inputDigest, f.Seq, f.Tick, f.TrackID)))
	state := binary.BigEndian.Uint64(key[:8]) | 1 // never zero
	out := make([]byte, FrameBytes)
	for i := 0; i < len(out); i += 8 {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		binary.BigEndian.PutUint64(out[i:], state*0x2545F4914F6CDD1D)
	}
	return out
}

// HashPixels returns the SHA-256 hex digest of a frame's pixels.
func HashPixels(p []byte) string {
	sum := sha256.Sum256(p)
	return fmt.Sprintf("%x", sum)
}

// Name returns the file name of a frame sequence number.
func Name(seq uint32) string {
	return fmt.Sprintf("f-%06d.rgba", seq)
}

// ExportRange writes frames[from:to] into dir and returns their metadata.
// Existing files with matching content are left untouched, so interrupted
// exports resume idempotently.
func ExportRange(dir string, seed uint64, inputDigest string, frames []timeline.FrameRef, from, to int) ([]FrameMeta, error) {
	if from < 0 || to > len(frames) || from > to {
		return nil, model.New(model.CodeOutOfRange, "render:range", -1,
			"frame range [%d,%d) outside %d frames", from, to, len(frames))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, model.New(model.CodeIO, "render:dir", -1, "mkdir: %v", err)
	}
	metas := make([]FrameMeta, 0, to-from)
	for i := from; i < to; i++ {
		f := frames[i]
		px := Pixels(seed, inputDigest, f)
		sum := HashPixels(px)
		path := filepath.Join(dir, Name(f.Seq))
		if existing, err := os.ReadFile(path); err == nil && HashPixels(existing) == sum {
			metas = append(metas, meta(f, sum)) // already exported, identical
			continue
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, px, 0o644); err != nil {
			return nil, model.New(model.CodeIO, "render:frame", -1, "write %s: %v", path, err)
		}
		if err := os.Rename(tmp, path); err != nil {
			return nil, model.New(model.CodeIO, "render:frame", -1, "rename %s: %v", path, err)
		}
		metas = append(metas, meta(f, sum))
	}
	return metas, nil
}

func meta(f timeline.FrameRef, sum string) FrameMeta {
	return FrameMeta{Seq: f.Seq, Tick: f.Tick, TrackID: f.TrackID, SHA256: sum}
}

// HashFile recomputes the SHA-256 of a stored frame file.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
