package manifest

import (
	"encoding/json"

	"medialab/internal/clock"
)

// v1 is the original checklist layout: planning inputs sit at the top
// level and every track carries its own segment list.
type v1Document struct {
	Version      string   `json:"version"`
	ID           string   `json:"id"`
	CreatedAt    string   `json:"created_at"`
	QualityFloor float64  `json:"quality_floor,omitempty"`
	MaxBitrate   int64    `json:"max_bitrate,omitempty"`
	BudgetMs     int64    `json:"budget_ms,omitempty"`
	Files        []v1File `json:"files"`
}

type v1File struct {
	Path           string    `json:"path"`
	SizeBytes      int64     `json:"size_bytes"`
	SHA256         string    `json:"sha256"`
	MovieTimescale uint32    `json:"movie_timescale"`
	Tracks         []v1Track `json:"tracks"`
}

type v1Track struct {
	ID           uint32    `json:"id"`
	Kind         string    `json:"kind"`
	Codec        string    `json:"codec"`
	Timescale    uint32    `json:"timescale"`
	ChannelCount uint16    `json:"channel_count,omitempty"`
	SampleRate   uint32    `json:"sample_rate,omitempty"`
	Width        uint32    `json:"width,omitempty"`
	Height       uint32    `json:"height,omitempty"`
	FrameRate    string    `json:"frame_rate,omitempty"`
	Color        *Color    `json:"color,omitempty"`
	Keyframes    []int     `json:"keyframes"`
	EditList     []Edit    `json:"edit_list"`
	Segments     []Segment `json:"segments"`
}

func decodeV1(data []byte) (*Manifest, error) {
	var doc v1Document
	if err := decodeStrict(data, &doc); err != nil {
		return nil, clock.Wrap(0, 0, clock.StageManifest, "decode_v1", err)
	}
	m := &Manifest{
		Version:      V1,
		ID:           doc.ID,
		CreatedAt:    doc.CreatedAt,
		QualityFloor: doc.QualityFloor,
		MaxBitrate:   doc.MaxBitrate,
		BudgetMs:     doc.BudgetMs,
	}
	for _, f := range doc.Files {
		mf := MediaFile{
			Path: f.Path, SizeBytes: f.SizeBytes, SHA256: f.SHA256,
			MovieTimescale: f.MovieTimescale,
		}
		for _, t := range f.Tracks {
			mf.Tracks = append(mf.Tracks, Track{
				ID: t.ID, Kind: t.Kind, Codec: t.Codec, Timescale: t.Timescale,
				ChannelCount: t.ChannelCount, SampleRate: t.SampleRate,
				Width: t.Width, Height: t.Height, FrameRate: t.FrameRate,
				Color: t.Color, Keyframes: t.Keyframes, EditList: t.EditList,
				Segments: t.Segments,
			})
		}
		m.Files = append(m.Files, mf)
	}
	return m, nil
}

func encodeV1(m *Manifest) ([]byte, error) {
	doc := v1Document{
		Version: string(V1), ID: m.ID, CreatedAt: m.CreatedAt,
		QualityFloor: m.QualityFloor, MaxBitrate: m.MaxBitrate, BudgetMs: m.BudgetMs,
	}
	for _, f := range m.Files {
		f1 := v1File{Path: f.Path, SizeBytes: f.SizeBytes, SHA256: f.SHA256, MovieTimescale: f.MovieTimescale}
		for _, t := range f.Tracks {
			f1.Tracks = append(f1.Tracks, v1Track{
				ID: t.ID, Kind: t.Kind, Codec: t.Codec, Timescale: t.Timescale,
				ChannelCount: t.ChannelCount, SampleRate: t.SampleRate,
				Width: t.Width, Height: t.Height, FrameRate: t.FrameRate,
				Color: t.Color, Keyframes: t.Keyframes, EditList: t.EditList,
				Segments: t.Segments,
			})
		}
		doc.Files = append(doc.Files, f1)
	}
	return marshalDeterministic(doc)
}

// marshalDeterministic emits two-space indented JSON with a trailing
// newline; encoding/json sorts object keys, so output is byte-stable.
func marshalDeterministic(v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
