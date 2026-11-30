// Package fixture generates every sample the kernel is tested and demoed
// against. Nothing is downloaded and no external file is referenced: streams
// come from FFmpeg's built-in lavfi sources, indexes are derived by the
// kernel's own parser and corrupted copies are produced by flipping a byte at
// a caller-chosen offset so the corrupt-input tests have a known first byte.
package fixture

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"media-check/internal/fault"
)

// Codec is a fixture codec selector.
type Codec string

const (
	H264 Codec = "h264"
	H265 Codec = "h265"
	AV1  Codec = "av1"
)

// AllCodecs lists the codecs the demo covers.
func AllCodecs() []Codec { return []Codec{H264, H265, AV1} }

// ParseCodecs turns a comma list into codecs, rejecting unknown names.
func ParseCodecs(s string) ([]Codec, error) {
	var out []Codec
	seen := map[Codec]bool{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		c := Codec(part)
		switch c {
		case H264, H265, AV1:
		default:
			return nil, fault.New(fault.CodeCodecUnsupported, fault.OffsetUnknown, "codec %q", part)
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fault.New(fault.CodeUsage, fault.OffsetUnknown, "no codecs selected")
	}
	return out, nil
}

// Config controls fixture generation.
type Config struct {
	Dir     string
	Codecs  []Codec
	Width   int
	Height  int
	Rate    int
	Seconds float64
}

func (c Config) normalized() Config {
	if c.Width <= 0 {
		c.Width = 96
	}
	if c.Height <= 0 {
		c.Height = 54
	}
	if c.Rate <= 0 {
		c.Rate = 10
	}
	if c.Seconds <= 0 {
		c.Seconds = 1
	}
	if len(c.Codecs) == 0 {
		c.Codecs = AllCodecs()
	}
	return c
}

// Source names the files generated for one codec.
type Source struct {
	Codec   Codec
	Raw     string // Annex B or OBU elementary stream
	MP4     string // muxed container with audio
	Corrupt string // copy of Raw with byte CorruptAt flipped
}

// Set is the generated fixture set.
type Set struct {
	Dir        string
	Sources    map[Codec]Source
	CorruptAt  int64
	SampleRate int
}

// Generate writes the fixture set. progress, when non-nil, receives human
// readable lines.
func Generate(ctx context.Context, cfg Config, corruptAt int64, progress func(string)) (*Set, error) {
	cfg = cfg.normalized()
	if corruptAt < 0 {
		corruptAt = 37
	}
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return nil, fault.Wrap(fault.CodeUsage, fault.OffsetUnknown, err, "create workdir")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return nil, fault.Wrap(fault.CodeDecodeFailed, fault.OffsetUnknown, err, "ffmpeg is required to generate fixtures")
	}
	set := &Set{Dir: cfg.Dir, Sources: map[Codec]Source{}, CorruptAt: corruptAt, SampleRate: 48000}
	for _, c := range cfg.Codecs {
		src, err := generateOne(ctx, cfg, c)
		if err != nil {
			return nil, err
		}
		// Corrupt copy: flip the low bit of the byte at corruptAt.
		raw, err := os.ReadFile(src.Raw)
		if err != nil {
			return nil, fault.Wrap(fault.CodeDecodeFailed, fault.OffsetUnknown, err, "read raw")
		}
		if corruptAt >= int64(len(raw)) {
			return nil, fault.New(fault.CodeUsage, corruptAt,
				"corrupt offset %d is beyond %s (%d bytes)", corruptAt, filepath.Base(src.Raw), len(raw))
		}
		tampered := append([]byte(nil), raw...)
		tampered[corruptAt] ^= 0x01
		src.Corrupt = filepath.Join(cfg.Dir, string(c)+"-corrupt.raw")
		if err := os.WriteFile(src.Corrupt, tampered, 0o644); err != nil {
			return nil, fault.Wrap(fault.CodeUsage, fault.OffsetUnknown, err, "write corrupt copy")
		}
		set.Sources[c] = src
		if progress != nil {
			progress(fmt.Sprintf("fixture %s: %s (%d bytes), %s", c,
				filepath.Base(src.Raw), len(raw), filepath.Base(src.MP4)))
		}
	}
	return set, nil
}

func generateOne(ctx context.Context, cfg Config, c Codec) (Source, error) {
	dir := cfg.Dir
	src := Source{Codec: c}
	dur := fmt.Sprintf("%.3f", cfg.Seconds)
	video := fmt.Sprintf("testsrc2=size=%dx%d:rate=%d:duration=%s", cfg.Width, cfg.Height, cfg.Rate, dur)
	audio := fmt.Sprintf("sine=frequency=440:sample_rate=48000:duration=%s", dur)
	base := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-fflags", "+bitexact",
		"-f", "lavfi", "-i", video}
	var enc []string
	var rawName, mp4Name string
	switch c {
	case H264:
		enc = []string{"-c:v", "libx264", "-preset", "ultrafast", "-g", "5", "-bf", "0",
			"-pix_fmt", "yuv420p"}
		rawName, mp4Name = "h264.raw", "h264.mp4"
		encRaw := append(append([]string{}, enc...), "-f", "h264")
		if err := runFF(ctx, append(append([]string{}, base...), append(encRaw, "-y", filepath.Join(dir, rawName))...)); err != nil {
			return src, err
		}
		src.Raw = filepath.Join(dir, rawName)
	case H265:
		enc = []string{"-c:v", "libx265", "-preset", "ultrafast", "-g", "5",
			"-x265-params", "log-level=none:bframes=0", "-pix_fmt", "yuv420p"}
		rawName, mp4Name = "h265.raw", "h265.mp4"
		encRaw := append(append([]string{}, enc...), "-f", "hevc")
		if err := runFF(ctx, append(append([]string{}, base...), append(encRaw, "-y", filepath.Join(dir, rawName))...)); err != nil {
			return src, err
		}
		src.Raw = filepath.Join(dir, rawName)
	case AV1:
		enc = []string{"-c:v", "libsvtav1", "-preset", "11", "-g", "5", "-pix_fmt", "yuv420p"}
		rawName, mp4Name = "av1.raw", "av1.mp4"
		encRaw := append(append([]string{}, enc...), "-f", "obu")
		if err := runFF(ctx, append(append([]string{}, base...), append(encRaw, "-y", filepath.Join(dir, rawName))...)); err != nil {
			return src, err
		}
		src.Raw = filepath.Join(dir, rawName)
	default:
		return src, fault.New(fault.CodeCodecUnsupported, fault.OffsetUnknown, "%v", c)
	}
	// Muxed container with audio for the offscreen measurement path.
	mp4Args := append([]string{}, base...)
	mp4Args = append(mp4Args, "-f", "lavfi", "-i", audio)
	mp4Args = append(mp4Args, enc...)
	if c == H265 {
		mp4Args = append(mp4Args, "-tag:v", "hvc1")
	}
	mp4Args = append(mp4Args, "-c:a", "aac", "-map_metadata", "-1",
		"-flags", "+bitexact", "-movflags", "+faststart", "-y", filepath.Join(dir, mp4Name))
	if err := runFF(ctx, mp4Args); err != nil {
		return src, err
	}
	src.MP4 = filepath.Join(dir, mp4Name)
	return src, nil
}

func runFF(ctx context.Context, args []string) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fault.Interrupted("fixture generation")
		}
		return fault.Wrap(fault.CodeDecodeFailed, fault.OffsetUnknown, err,
			"ffmpeg: %s", strings.TrimSpace(stderr.String()))
	}
	return nil
}

// Digest is a short SHA-256 prefix used in fixture summaries.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:16]
}

// ExpectedFrames is the frame count the configured duration and rate produce.
func (c Config) ExpectedFrames() int {
	c = c.normalized()
	return int(c.Seconds * float64(c.Rate))
}
