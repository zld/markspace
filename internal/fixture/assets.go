package fixture

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mediasync/internal/bitstream"
	"mediasync/internal/subtitle"
)

// Asset is one generated file on disk.
type Asset struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	SHA  string `json:"sha256"`
}

// Manifest is the generated asset set's description. It is written next to the
// assets and read back by the demo pipeline.
type Manifest struct {
	Seed          int64  `json:"seed"`
	Codec         string `json:"codec"`
	Frames        int    `json:"frames"`
	KeyInterval   int    `json:"key_interval"`
	FPS           int    `json:"fps"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	Seconds       int    `json:"seconds"`
	SampleRate    int    `json:"sample_rate"`
	Channels      int    `json:"channels"`
	BitsPerSample int    `json:"bits_per_sample"`
	VideoBytes    int64  `json:"video_bytes"`
	PCMBytes      int64  `json:"pcm_bytes"`
	// Sounds maps an effect name to its start tick on the SFX PCM track.
	Sounds []SoundCue `json:"sounds"`
	// Dialogue maps an anchor name to its start tick on the RTP track.
	Dialogue []DialogueCue `json:"dialogue"`
	Assets   []Asset       `json:"assets"`
}

// SoundCue is an effect placed on the SFX track.
type SoundCue struct {
	Name  string `json:"name"`
	Start int64  `json:"start_tick"`
	End   int64  `json:"end_tick"`
}

// DialogueCue is one spoken line on the dialogue track.
type DialogueCue struct {
	Anchor string `json:"anchor"`
	Text   string `json:"text"`
	Start  int64  `json:"start_tick"`
	End    int64  `json:"end_tick"`
}

// Names of the generated files.
const (
	VideoFile    = "video.h264"
	IndexFile    = "keyframes.idx"
	SubtitleFile = "dialogue.srt"
	PCMFile      = "sfx.pcm"
	RTPFile      = "dialogue.rtp"
	MP4File      = "container.mp4"
	ManifestFile = "manifest.json"
)

// Generate writes the asset set for spec into dir (which must be empty or
// nonexistent). It is deterministic: the same spec always yields identical
// bytes and therefore identical hashes.
func Generate(dir string, spec Spec) (Manifest, error) {
	if err := spec.Validate(); err != nil {
		return Manifest{}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Manifest{}, err
	}
	m := Manifest{
		Seed: spec.Seed, Codec: string(spec.Codec), Frames: spec.Frames,
		KeyInterval: spec.KeyInterval, FPS: spec.FPS, Width: spec.Width, Height: spec.Height,
		Seconds: spec.Seconds, SampleRate: spec.SampleRate, Channels: spec.Channels,
		BitsPerSample: spec.BitsPerSample,
	}
	video := spec.Build()
	m.VideoBytes = int64(len(video))
	if err := writeAsset(dir, VideoFile, video, &m); err != nil {
		return m, err
	}
	idx, err := buildIndex(video, spec)
	if err != nil {
		return m, err
	}
	if err := writeAsset(dir, IndexFile, idx, &m); err != nil {
		return m, err
	}
	m.Dialogue, m.Sounds = timelineCues(spec)
	srt := buildSRT(m.Dialogue)
	if err := writeAsset(dir, SubtitleFile, srt, &m); err != nil {
		return m, err
	}
	pcm := BuildPCM(spec)
	m.PCMBytes = int64(len(pcm))
	if err := writeAsset(dir, PCMFile, pcm, &m); err != nil {
		return m, err
	}
	rtp, err := buildRTP(m.Dialogue, spec)
	if err != nil {
		return m, err
	}
	if err := writeAsset(dir, RTPFile, rtp, &m); err != nil {
		return m, err
	}
	mp4 := buildMP4(video, spec)
	if err := writeAsset(dir, MP4File, mp4, &m); err != nil {
		return m, err
	}
	m.Assets = append(m.Assets, ManifestAsset(dir, ManifestFile))
	sort.Slice(m.Assets, func(i, j int) bool { return m.Assets[i].Name < m.Assets[j].Name })
	if err := writeManifest(dir, &m); err != nil {
		return m, err
	}
	return m, nil
}

// ManifestAsset returns the Asset record for a file already in dir.
func ManifestAsset(dir, name string) Asset {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return Asset{Name: name}
	}
	return Asset{Name: name, Size: int64(len(data)), SHA: sha256Hex(data)}
}

// buildIndex lists every scanned keyframe. ptss follow the keyframe cadence.
func buildIndex(video []byte, spec Spec) ([]byte, error) {
	scan, err := bitstream.Scan(spec.Codec, video, int64(len(video)))
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# keyframe index timescale=%d\n", VideoTicksPerSecond)
	sample := 0
	for _, u := range scan.Units {
		if !u.Keyframe {
			continue
		}
		sample++
		fmt.Fprintf(&b, "%d,%d,%d\n", sample, u.Start, int64(sample-1)*spec.KeyframeSampleDuration())
	}
	return []byte(b.String()), nil
}

// timelineCues lays dialogue and effects on the timeline. Dialogue moves on
// RTP timestamps at the audio clock; effects sit on the PCM track.
func timelineCues(spec Spec) ([]DialogueCue, []SoundCue) {
	lines := []string{
		"Welcome to the scene.",
		"The signal holds.",
		"Cut and print.",
	}
	var dialogue []DialogueCue
	per := int64(AudioTicksPerSecond) * int64(spec.Seconds) / int64(len(lines)+1)
	for i, text := range lines {
		start := per * int64(i+1)
		dialogue = append(dialogue, DialogueCue{
			Anchor: fmt.Sprintf("line-%d", i+1),
			Text:   text,
			Start:  start,
			End:    start + int64(AudioTicksPerSecond)/2,
		})
	}
	// Effects land at three fixed points on the SFX track.
	var sounds []SoundCue
	for i := 0; i < 3; i++ {
		start := int64(PCMTimescale) * int64(i) / 2
		sounds = append(sounds, SoundCue{Name: fmt.Sprintf("sfx-%d", i+1), Start: start, End: start + int64(PCMTimescale)/8})
	}
	return dialogue, sounds
}

func buildSRT(dialogue []DialogueCue) []byte {
	var b strings.Builder
	for i, d := range dialogue {
		fmt.Fprintf(&b, "%d\n", i+1)
		fmt.Fprintf(&b, "%s --> %s\n", subtitle.FormatMS(d.Start*1000/AudioTicksPerSecond), subtitle.FormatMS(d.End*1000/AudioTicksPerSecond))
		fmt.Fprintf(&b, "#anchor:%s\n", d.Anchor)
		fmt.Fprintf(&b, "%s\n\n", d.Text)
	}
	return []byte(b.String())
}

// buildRTP packetizes a seeded dialogue payload covering the whole timeline.
// One packet carries 400 bytes and advances the media clock by one video frame
// at the audio timescale, so every dialogue start tick lands on a packet
// boundary.
func buildRTP(dialogue []DialogueCue, spec Spec) ([]byte, error) {
	const perPacket = 400
	nFrames := spec.Seconds * spec.FPS
	payload := DeterministicBytes(spec.Seed<<1|1, nFrames*perPacket)
	packets, err := bitstream.PacketizeRTP(payload, 0x0b0b0b0b, 111, AudioTicksPerSecond, spec.FPS, perPacket)
	if err != nil {
		return nil, err
	}
	if len(packets) != nFrames {
		return nil, fmt.Errorf("fixture: rtp packet count %d, want %d", len(packets), nFrames)
	}
	var out bytes.Buffer
	for _, p := range packets {
		out.Write(p)
	}
	_ = dialogue
	return out.Bytes(), nil
}

func writeAsset(dir, name string, data []byte, m *Manifest) error {
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		return err
	}
	m.Assets = append(m.Assets, Asset{Name: name, Size: int64(len(data)), SHA: sha256Hex(data)})
	return nil
}
