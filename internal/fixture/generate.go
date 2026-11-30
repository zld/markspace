// Package fixture generates the self-contained sample corpus used by the
// demo and by the tests. Nothing is downloaded: media is synthesized by
// FFmpeg from lavfi sources, written as segmented MP4, remuxed to a
// transport stream per rendition, then wrapped in RTP for the capture.
//
// The generator also owns the injection set. Injections are expressed as
// deterministic byte/ordinal edits so the expected anomaly list can be
// derived from the same parameters that produced the damage.
package fixture

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
)

// Rendition describes one published bitrate.
type Rendition struct {
	Name       string    `json:"name"`
	Width      int       `json:"width"`
	Height     int       `json:"height"`
	VideoBPS   int64     `json:"video_bps"`
	AudioBPS   int64     `json:"audio_bps"`
	SegmentSec int       `json:"segment_sec"`
	FrameRate  int       `json:"frame_rate"`
	AudioRate  int       `json:"audio_rate"`
	TSFile     string    `json:"ts_file"`
	Segments   []Segment `json:"segments"`
}

// Segment is one published fragment with what the manifest claims about it.
type Segment struct {
	Index           int    `json:"index"`
	MP4File         string `json:"mp4_file"`
	TSFile          string `json:"ts_file"`
	StartTicks      int64  `json:"start_ticks"` // at SegmentTimescale
	ClaimedDurTicks int64  `json:"claimed_duration_ticks"`
	DurationMS      int64  `json:"claimed_duration_ms"`
	VideoFrames     int    `json:"video_frames"`
	TimeScale       uint32 `json:"timescale"`
	StartMS         int64  `json:"start_ms"`
	EndMS           int64  `json:"end_ms"`
	Hash            string `json:"sha256"`
	TSSize          int64  `json:"ts_bytes"`
	TSHash          string `json:"ts_sha256"`
}

// SegmentTimescale is the manifest time base: 90 kHz, the same integer base
// used everywhere else so durations compare without floating point.
const SegmentTimescale int64 = 90_000

// Manifest is the published playlist plus per-rendition claims.
type Manifest struct {
	Version      int         `json:"version"`
	Source       string      `json:"source"`
	DurationMS   int64       `json:"duration_ms"`
	FrameRateNum int         `json:"frame_rate_num"`
	FrameRateDen int         `json:"frame_rate_den"`
	AudioRate    int         `json:"audio_rate"`
	Renditions   []Rendition `json:"renditions"`
}

// Options configure generation.
type Options struct {
	// Dir is the output root; media/ and manifest.json live beneath it.
	Dir string
	// DurationMS is the total source duration.
	DurationMS int
	// Seed selects the deterministic input ordering for RTP wrapping.
	Seed int64
	// Inject selects which damage classes to apply.
	Inject Injections
	// NoFFmpeg generates a structurally valid synthetic stream without
	// invoking FFmpeg. Used only when the host has no encoder.
	NoFFmpeg bool
}

// Injections toggles each damage class produced by the generator.
type Injections struct {
	Reorder      bool `json:"reorder"`
	Duplicates   bool `json:"duplicates"`
	BurstLoss    bool `json:"burst_loss"`
	PCRWrap      bool `json:"pcr_wrap"`
	PSICRCOr     bool `json:"psi_crc"`
	PSIVersion   bool `json:"psi_version"`
	Truncated    bool `json:"truncated"`
	CorruptCheck bool `json:"corrupt_checkpoint"`
	Bandwidth    bool `json:"bandwidth"`
}

// All returns every media-level injection enabled. Checkpoint damage is not
// a media edit; it is requested explicitly with --corrupt-checkpoint (or the
// corrupt-checkpoint item in --inject), which lets a plain `--inject all
// --resume` always observe a clean resume.
func All() Injections {
	return Injections{
		Reorder: true, Duplicates: true, BurstLoss: true, PCRWrap: true,
		PSICRCOr: true, PSIVersion: true, Truncated: true, Bandwidth: true,
	}
}

// AllWithCheckpoint returns All plus checkpoint damage.
func AllWithCheckpoint() Injections {
	in := All()
	in.CorruptCheck = true
	return in
}

// ParseInjections parses a comma-separated list such as "all" or
// "reorder,duplicates" or "none".
func ParseInjections(s string) (Injections, error) {
	switch s {
	case "", "none":
		return Injections{}, nil
	}
	var in Injections
	for _, part := range splitList(s) {
		if part == "all" {
			all := All()
			in.Reorder = in.Reorder || all.Reorder
			in.Duplicates = in.Duplicates || all.Duplicates
			in.BurstLoss = in.BurstLoss || all.BurstLoss
			in.PCRWrap = in.PCRWrap || all.PCRWrap
			in.PSICRCOr = in.PSICRCOr || all.PSICRCOr
			in.PSIVersion = in.PSIVersion || all.PSIVersion
			in.Truncated = in.Truncated || all.Truncated
			in.Bandwidth = in.Bandwidth || all.Bandwidth
			continue
		}
		switch part {
		case "reorder":
			in.Reorder = true
		case "duplicates", "dup":
			in.Duplicates = true
		case "burst-loss", "loss":
			in.BurstLoss = true
		case "pcr-wrap", "pcr":
			in.PCRWrap = true
		case "psi-crc", "crc":
			in.PSICRCOr = true
		case "psi-version", "version":
			in.PSIVersion = true
		case "truncated", "truncate":
			in.Truncated = true
		case "corrupt-checkpoint", "checkpoint":
			in.CorruptCheck = true
		case "bandwidth", "bw":
			in.Bandwidth = true
		default:
			return in, fmt.Errorf("unknown injection %q", part)
		}
	}
	return in, nil
}

func splitList(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ',' || r == '+' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// Any reports whether at least one class is enabled.
func (in Injections) Any() bool { return in != (Injections{}) }

// Labels returns the enabled classes in a stable order for output.
func (in Injections) Labels() []string {
	var out []string
	add := func(on bool, name string) {
		if on {
			out = append(out, name)
		}
	}
	add(in.Reorder, "reorder")
	add(in.Duplicates, "duplicates")
	add(in.BurstLoss, "burst-loss")
	add(in.PCRWrap, "pcr-wrap")
	add(in.PSICRCOr, "psi-crc")
	add(in.PSIVersion, "psi-version")
	add(in.Truncated, "truncated")
	add(in.CorruptCheck, "corrupt-checkpoint")
	add(in.Bandwidth, "bandwidth")
	return out
}

// Generate writes the media tree and manifest under opts.Dir. It is
// idempotent: identical options produce byte-identical files.
func Generate(opts Options) (*Manifest, error) {
	if opts.DurationMS <= 0 {
		opts.DurationMS = 3200
	}
	mediaDir := filepath.Join(opts.Dir, "media")
	// Regeneration must not inherit fragments from a previous run with a
	// different injection set; only the media tree is replaced, so an index
	// or report directory beside it is left alone.
	if err := os.RemoveAll(mediaDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		return nil, err
	}
	if opts.NoFFmpeg {
		return generateSynthetic(opts, mediaDir)
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return nil, fmt.Errorf("ffmpeg not found in PATH: %w", err)
	}
	return generateFFmpeg(opts, mediaDir)
}

// HashFile returns the lowercase hex SHA-256 of a file.
func HashFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// WriteManifest serializes m deterministically.
func WriteManifest(path string, m *Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644)
}

// loadManifest reads a manifest written by WriteManifest.
func loadManifest(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// renditionSpecs returns the fixed ladder shared by every generated corpus.
func renditionSpecs() []Rendition {
	// 25 fps, 800 ms segments, 4 segments at 3200 ms total.
	return []Rendition{
		{Name: "240p", Width: 426, Height: 240, VideoBPS: 200_000, AudioBPS: 48_000},
		{Name: "480p", Width: 854, Height: 480, VideoBPS: 700_000, AudioBPS: 64_000},
		{Name: "720p", Width: 1280, Height: 720, VideoBPS: 1_800_000, AudioBPS: 96_000},
	}
}

// sortSegments keeps the published order deterministic.
func sortSegments(segs []Segment) {
	sort.Slice(segs, func(i, j int) bool { return segs[i].Index < segs[j].Index })
}
