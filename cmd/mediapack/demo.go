package main

import (
	"path/filepath"

	"mediapack/internal/ingest"
)

// generateInputs writes the self-contained demo inputs into dir/inputs
// and returns their directory-relative paths. The set carries conflicting
// color metadata, two bitrate sources and multi-channel audio, exercising
// every metadata rule of the kernel.
func generateInputs(dir, corrupt string) ([]string, error) {
	mp4Path := filepath.Join(dir, "inputs", "video.mp4")
	err := ingest.WriteMP4(mp4Path, []ingest.MP4TrackSpec{
		{
			Kind: ingest.KindVideo, TrackID: 1, Timescale: 30000,
			Width: 640, Height: 360, Rotation: 90,
			Crop:      &ingest.Crop{Top: 2, Left: 4, Bottom: 2, Right: 4},
			Color:     &ingest.NCLX{Primaries: 1, Transfer: 1, Matrix: 1}, // bt709
			ColorAlt:  "bt2020", // conflicting secondary description
			Timing:    []ingest.SampleTiming{{Delta: 1001, Count: 12}},
		},
		{
			Kind: ingest.KindAudio, TrackID: 2, Timescale: 48000,
			Layout: "stereo", SampleRate: 48000,
		},
	})
	if err != nil {
		return nil, err
	}
	mxfPath := filepath.Join(dir, "inputs", "clip.mxf")
	err = ingest.WriteMXF(mxfPath, ingest.MXFSpec{
		Video: []ingest.MXFVideoSpec{{
			TrackID: 11, Timescale: 2997, Width: 320, Height: 180,
			Rotation: 0, Crop: ingest.Crop{Top: 1, Left: 1, Bottom: 1, Right: 1},
			Color: "bt709", Delta: 100, Count: 12,
		}},
		Audio: []ingest.MXFAudioSpec{
			{TrackID: 12, SampleRate: 44100, Layout: "5.1"},
		},
		Corrupt: corrupt,
	})
	if err != nil {
		return nil, err
	}
	return []string{filepath.Join("inputs", "video.mp4"), filepath.Join("inputs", "clip.mxf")}, nil
}
