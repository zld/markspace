// Package fixtures generates the acceptance media and manifests used by
// the command line demo. Everything is produced from code; no external
// media is referenced.
package fixtures

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/pion/rtp"

	"medialab/internal/manifest"
	"medialab/internal/media"
	"medialab/internal/verify"
)

// Names of the generated files.
const (
	AudioFile    = "audio.mp4"
	VideoFile    = "video.mp4"
	ConflictFile = "conflict.mp4"
	CorruptFile  = "corrupt.mp4"
	V1Manifest   = "v1.json"
	CorruptJSON  = "corrupt.json"
	ConflictJSON = "conflict.json"
)

// audioTimescale is the audio track clock.
const audioTimescale = 48000

// audioEditStart is the nonzero media start of the audio edit, in track
// ticks (100 ms).
const audioEditStart = 4800

// Summary describes the generated fixture directory.
type Summary struct {
	Dir           string
	Tracks        int
	AudioSegments int
	VideoSegments int
	RTPPackets    int
}

// Generate writes every fixture into dir, creating it if needed.
func Generate(dir string) (*Summary, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	sum := &Summary{Dir: dir}

	audio, err := buildAudio()
	if err != nil {
		return nil, err
	}
	if err := audio.WriteFile(filepath.Join(dir, AudioFile)); err != nil {
		return nil, err
	}
	video, err := buildVideo()
	if err != nil {
		return nil, err
	}
	if err := video.WriteFile(filepath.Join(dir, VideoFile)); err != nil {
		return nil, err
	}
	conflict, err := buildConflict()
	if err != nil {
		return nil, err
	}
	if err := conflict.WriteFile(filepath.Join(dir, ConflictFile)); err != nil {
		return nil, err
	}
	corrupt, err := buildCorrupt()
	if err != nil {
		return nil, err
	}
	if err := corrupt.WriteFile(filepath.Join(dir, CorruptFile)); err != nil {
		return nil, err
	}

	v1, err := manifestFor(dir, audio, video)
	if err != nil {
		return nil, err
	}
	if err := manifest.WriteFile(filepath.Join(dir, V1Manifest), v1); err != nil {
		return nil, err
	}
	sum.AudioSegments = len(v1.Files[0].Tracks[0].Segments)
	sum.VideoSegments = len(v1.Files[1].Tracks[0].Segments)
	sum.Tracks = len(v1.Files)
	for _, f := range v1.Files {
		for _, t := range f.Tracks {
			for _, s := range t.Segments {
				if s.RTP != nil {
					sum.RTPPackets++
				}
			}
		}
	}

	corruptManifest := &manifest.Manifest{
		Version: manifest.V1, ID: "corrupt-fixture", CreatedAt: "2026-01-01T00:00:00Z",
		Files: []manifest.MediaFile{{
			Path: CorruptFile, SizeBytes: int64(len(corrupt.Bytes)),
			MovieTimescale: 1000,
			Tracks: []manifest.Track{{
				ID: 9, Kind: "audio", Codec: "mp4a", Timescale: audioTimescale,
				ChannelCount: 2, SampleRate: audioTimescale,
			}},
		}},
	}
	if err := manifest.WriteFile(filepath.Join(dir, CorruptJSON), corruptManifest); err != nil {
		return nil, err
	}

	conflictManifest := &manifest.Manifest{
		Version: manifest.V1, ID: "conflict-fixture", CreatedAt: "2026-01-01T00:00:00Z",
		QualityFloor: 0.95, MaxBitrate: 12_000_000, BudgetMs: 300_000,
		Files: []manifest.MediaFile{{
			Path: ConflictFile, SizeBytes: int64(len(conflict.Bytes)),
			MovieTimescale: 1000,
			Tracks: []manifest.Track{{
				ID: 1, Kind: "audio", Codec: "mp4a", Timescale: audioTimescale,
				// The manifest claims six channels; the media declares two.
				// The planner must use the media value and explain the clash.
				ChannelCount: 6, SampleRate: audioTimescale,
			}},
		}},
	}
	if err := manifest.WriteFile(filepath.Join(dir, ConflictJSON), conflictManifest); err != nil {
		return nil, err
	}
	return sum, nil
}

// audioSpec is a sparse-keyframe audio track: 24 samples of 20 ms each
// (960 ticks at 48 kHz), sync every 6 samples.
func audioSpec() media.SampleSpec {
	count := 24
	sizes := make([]int, count)
	deltas := make([]int, count)
	sync := map[int]bool{}
	for i := 0; i < count; i++ {
		sizes[i] = 160 + (i%4)*16
		deltas[i] = 960
		if i%6 == 0 {
			sync[i] = true
		}
	}
	return media.SampleSpec{Count: count, Sizes: sizes, Deltas: deltas, Sync: sync}
}

func buildAudio() (*media.Media, error) {
	return media.BuildAudio(media.AudioTrack{
		ID: 1, Timescale: audioTimescale, ChannelCount: 2, SampleRate: audioTimescale,
		Edits: []media.Edit{
			// 100 ms of black/silence before the programme starts.
			{SegmentDuration: 100, MediaTime: -1},
			// Programme starts at media time 100 ms.
			{SegmentDuration: 380, MediaTime: audioEditStart},
		},
	}, audioSpec())
}

func videoSpec() media.SampleSpec {
	count := 30
	sizes := make([]int, count)
	deltas := make([]int, count)
	sync := map[int]bool{}
	for i := 0; i < count; i++ {
		// Keyframes every 10 frames plus the first frame.
		if i%10 == 0 {
			sync[i] = true
			sizes[i] = 4800
		} else {
			sizes[i] = 1200 + (i%3)*120
		}
		deltas[i] = 3000 // 90000/30 = 1 frame
	}
	return media.SampleSpec{Count: count, Sizes: sizes, Deltas: deltas, Sync: sync}
}

func buildVideo() (*media.Media, error) {
	return media.BuildVideo(media.VideoTrack{
		ID: 2, Timescale: 90000, Width: 1920, Height: 1080,
		Color: &media.ColorNCLX{Primaries: 1, Transfer: 1, Matrix: 1, FullRange: false},
	}, videoSpec())
}

func buildConflict() (*media.Media, error) {
	return media.BuildAudio(media.AudioTrack{
		ID: 1, Timescale: 44100, ChannelCount: 2, SampleRate: 44100,
	}, media.SampleSpec{
		Count: 4, Sizes: []int{100, 100, 100, 100}, Deltas: []int{1024, 1024, 1024, 1024},
		Sync: map[int]bool{0: true},
	})
}

// buildCorrupt produces a file whose final chunk offset points past the end
// of the file, so the reader must report a locatable out-of-range sample.
func buildCorrupt() (*media.Media, error) {
	return media.BuildAudio(media.AudioTrack{
		ID: 9, Timescale: audioTimescale, ChannelCount: 2, SampleRate: audioTimescale,
	}, media.SampleSpec{
		Count: 6, Sizes: []int{100, 100, 100, 100, 100, 100},
		Deltas:         []int{960, 960, 960, 960, 960, 960},
		Sync:           map[int]bool{0: true},
		OOBChunkOffset: 1 << 24,
	})
}

// manifestFor builds the valid v1 checklist, including per-segment hashes
// computed from the actual media bytes and RTP extension data.
func manifestFor(dir string, audio, video *media.Media) (*manifest.Manifest, error) {
	// Audio segments cover presented media only: the edit starts at 100 ms
	// (4800 ticks) and each segment starts on a keyframe (every 6 samples).
	audioTrack, err := trackEntry(audio, 1, "audio", "mp4a", audioTimescale,
		[][]int64{{4800, 5760}, {10560, 5760}, {16320, 5760}})
	if err != nil {
		return nil, err
	}
	audioTrack.ChannelCount = 2
	audioTrack.SampleRate = audioTimescale
	audioTrack.EditList = []manifest.Edit{
		{SegmentDurationTicks: 100, MediaTimeTicks: -1},
		{SegmentDurationTicks: 380, MediaTimeTicks: audioEditStart},
	}
	if err := attachRTP(&audioTrack); err != nil {
		return nil, err
	}

	videoTrack, err := trackEntry(video, 2, "video", "avc1", 90000,
		[][]int64{{0, 30000}, {30000, 30000}, {60000, 30000}})
	if err != nil {
		return nil, err
	}
	videoTrack.Width = 1920
	videoTrack.Height = 1080
	videoTrack.FrameRate = "30/1"
	videoTrack.Color = &manifest.Color{Primaries: 1, Transfer: 1, Matrix: 1, FullRange: false}

	return &manifest.Manifest{
		Version: manifest.V1, ID: "media-fixture-v1", CreatedAt: "2026-01-01T00:00:00Z",
		QualityFloor: 0.95, MaxBitrate: 12_000_000, BudgetMs: 300_000,
		Files: []manifest.MediaFile{
			{
				Path: AudioFile, SizeBytes: int64(len(audio.Bytes)),
				SHA256: verify.HashBytes(audio.Bytes), MovieTimescale: 1000,
				Tracks: []manifest.Track{audioTrack},
			},
			{
				Path: VideoFile, SizeBytes: int64(len(video.Bytes)),
				SHA256: verify.HashBytes(video.Bytes), MovieTimescale: 1000,
				Tracks: []manifest.Track{videoTrack},
			},
		},
	}, nil
}

func trackEntry(m *media.Media, id uint32, kind, codec string, timescale uint32, windows [][]int64) (manifest.Track, error) {
	tr := manifest.Track{ID: id, Kind: kind, Codec: codec, Timescale: timescale}
	var placed *media.PlacedTrack
	for i := range m.Tracks {
		if m.Tracks[i].ID == id {
			placed = &m.Tracks[i]
		}
	}
	if placed == nil {
		return tr, fmt.Errorf("track %d missing from media", id)
	}
	for _, s := range placed.Samples {
		if s.Sync {
			tr.Keyframes = append(tr.Keyframes, s.Index)
		}
	}
	for i, w := range windows {
		start, duration := w[0], w[1]
		indices := m.SampleIndicesInWindow(id, start, duration)
		if len(indices) == 0 {
			return tr, fmt.Errorf("track %d segment %d covers no samples", id, i)
		}
		hash, err := m.HashSamples(id, indices)
		if err != nil {
			return tr, err
		}
		tr.Segments = append(tr.Segments, manifest.Segment{
			Name:              fmt.Sprintf("t%d-s%d", id, i),
			StartProgramTicks: start / 48,
			MediaTimeTicks:    start,
			DurationTicks:     duration,
			SHA256:            hash,
			KeyframeSample:    intPtr(indices[0]),
		})
	}
	return tr, nil
}

func intPtr(v int) *int { return &v }

// attachRTP adds a real RTP packet with an absolute-capture-time extension
// to the first audio segment.
func attachRTP(tr *manifest.Track) error {
	if len(tr.Segments) == 0 {
		return nil
	}
	var header rtp.Header
	header.Version = 2
	header.PayloadType = 111
	header.SequenceNumber = 4242
	header.Timestamp = 96000
	header.SSRC = 0xDEADBEEF
	capture := rtp.NewAbsCaptureTimeExtension(time.Unix(1_700_000_000, 0).UTC())
	payload, err := capture.Marshal()
	if err != nil {
		return err
	}
	if err := header.SetExtension(7, payload); err != nil {
		return err
	}
	body := []byte{0x01, 0x02, 0x03}
	raw := make([]byte, rtp.PacketMarshalSize(&header, body))
	n, err := rtp.MarshalPacketTo(raw, &header, body)
	if err != nil {
		return err
	}
	tr.Segments[0].RTP = &manifest.RTPExternal{
		ID:        7,
		Payload:   base64.StdEncoding.EncodeToString(raw[:n]),
		Timestamp: header.Timestamp,
		SSRC:      header.SSRC,
	}
	return nil
}
