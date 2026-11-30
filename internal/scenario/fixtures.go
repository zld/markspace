package scenario

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"mediasync/internal/fixture"
)

// FixtureSummary describes the samples the fixtures command wrote.
type FixtureSummary struct {
	OutDir string            `json:"out_dir"`
	Files  map[string]string `json:"files"` // role -> relative path
	Sizes  map[string]int64  `json:"sizes"` // role -> bytes
}

// WriteFixtures generates every self-contained sample the specification calls
// for under out: a keyframe-wrap MP4, a drifting rendition pair, a VFR MP4, a
// shuffled/lossy RTP stream, a truncated MP4 and an overlapping subtitle file.
// Each file is local and reproducible from seed. It returns a summary and
// writes it to out/fixtures.json.
func WriteFixtures(out string, seed int64) (*FixtureSummary, error) {
	if out == "" {
		return nil, fmt.Errorf("scenario: empty fixtures directory")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	sum := &FixtureSummary{OutDir: out, Files: map[string]string{}, Sizes: map[string]int64{}}
	add := func(role, name string, data []byte) error {
		if err := os.WriteFile(filepath.Join(out, name), data, 0o644); err != nil {
			return err
		}
		sum.Files[role] = name
		sum.Sizes[role] = int64(len(data))
		return nil
	}

	// Wrap: a long keyframe interval near the sequence wrap for MP4 timing.
	wrapMP4, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{videoSpec(1, 60)}, Seed: seed, StartWithMoov: true,
	})
	if err != nil {
		return nil, err
	}
	if err := add("wrap-mp4", "wrap.mp4", wrapMP4); err != nil {
		return nil, err
	}

	// Drift: two renditions, one with a synthetic clock offset; the aligner
	// corrects them.
	driftA, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{videoSpec(1, 30)}, Seed: seed, StartWithMoov: true,
	})
	if err != nil {
		return nil, err
	}
	driftB, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{videoSpec(2, 30)}, Seed: seed + 1, StartWithMoov: true,
	})
	if err != nil {
		return nil, err
	}
	if err := add("drift-a", "drift-a.mp4", driftA); err != nil {
		return nil, err
	}
	if err := add("drift-b", "drift-b.mp4", driftB); err != nil {
		return nil, err
	}

	// VFR: mixed per-frame durations.
	vfr, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{videoSpec(1, 30)}, Seed: seed, VFR: true, StartWithMoov: true,
	})
	if err != nil {
		return nil, err
	}
	if err := add("vfr-mp4", "vfr.mp4", vfr); err != nil {
		return nil, err
	}

	// Jitter + loss: a shuffled stream that crosses the sequence wrap with
	// recoverable packets.
	stream, err := fixture.GenerateRTP(fixture.RTPOptions{
		Track: "audio:64k", ClockRate: 48000, FirstSeq: 1000,
		PacketPeriod: 20, Count: 200, Seed: seed, DropEvery: 25,
		DuplicateEvery: 40, ShuffleSeed: seed + 1, WrapAfter: 65400, Jitter: true,
	})
	if err != nil {
		return nil, err
	}
	if _, err := fixture.WriteRTP(out, "loss.rtp", stream); err != nil {
		return nil, err
	}
	// A second copy with every packet present, modelling the recovery
	// channel.
	full, err := fixture.GenerateRTP(fixture.RTPOptions{
		Track: "audio:64k", ClockRate: 48000, FirstSeq: 1000,
		PacketPeriod: 20, Count: 200, Seed: seed, ShuffleSeed: seed + 1, WrapAfter: 65400, Jitter: true,
	})
	if err != nil {
		return nil, err
	}
	if _, err := fixture.WriteRTP(out, "loss-recovered.rtp", full); err != nil {
		return nil, err
	}
	sum.Files["loss-rtp"] = "loss.rtp"
	sum.Sizes["loss-rtp"] = fileSizeOf(filepath.Join(out, "loss.rtp"))
	sum.Files["loss-recovered-rtp"] = "loss-recovered.rtp"
	sum.Sizes["loss-recovered-rtp"] = fileSizeOf(filepath.Join(out, "loss-recovered.rtp"))

	// Truncated MP4.
	trunc := wrapMP4[:len(wrapMP4)-64]
	if err := add("truncated-mp4", "truncated.mp4", trunc); err != nil {
		return nil, err
	}

	// Overlapping subtitles.
	overlap := "1\n00:00:01,000 --> 00:00:04,000\nFirst\n\n2\n00:00:03,500 --> 00:00:06,000\nOverlap\n"
	if err := add("overlap-srt", "overlap.srt", []byte(overlap)); err != nil {
		return nil, err
	}

	b, err := json.MarshalIndent(sum, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(out, "fixtures.json"), append(b, '\n'), 0o644); err != nil {
		return nil, err
	}
	return sum, nil
}

// fileSizeOf returns a file's size, or 0 when it cannot be stat'ed.
func fileSizeOf(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}
