package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"medialab/internal/clock"
)

// v2 is the upgraded checklist layout: planning inputs move into a nested
// object, track layout becomes an explicit object with provenance, and the
// document carries a self-describing content digest.
type v2Document struct {
	Version      string     `json:"version"`
	ID           string     `json:"id"`
	CreatedAt    string     `json:"created_at"`
	MigratedFrom string     `json:"migrated_from,omitempty"`
	Planning     v2Planning `json:"planning"`
	Files        []v2File   `json:"files"`
	Digest       string     `json:"digest"`
}

type v2Planning struct {
	QualityFloor float64 `json:"quality_floor"`
	MaxBitrate   int64   `json:"max_bitrate"`
	BudgetMs     int64   `json:"budget_ms"`
}

type v2File struct {
	Path           string    `json:"path"`
	SizeBytes      int64     `json:"size_bytes"`
	SHA256         string    `json:"sha256"`
	MovieTimescale uint32    `json:"movie_timescale"`
	Tracks         []v2Track `json:"tracks"`
}

type v2Track struct {
	ID        uint32    `json:"id"`
	Kind      string    `json:"kind"`
	Codec     string    `json:"codec"`
	Timescale uint32    `json:"timescale"`
	Layout    v2Layout  `json:"layout"`
	Keyframes []int     `json:"keyframes"`
	EditList  []v2Edit  `json:"edit_list"`
	Segments  []Segment `json:"segments"`
}

type v2Layout struct {
	ChannelCount uint16   `json:"channel_count,omitempty"`
	SampleRate   uint32   `json:"sample_rate,omitempty"`
	Width        uint32   `json:"width,omitempty"`
	Height       uint32   `json:"height,omitempty"`
	FrameRate    string   `json:"frame_rate,omitempty"`
	Color        *v2Color `json:"color,omitempty"`
}

type v2Color struct {
	Primaries uint16 `json:"primaries"`
	Transfer  uint16 `json:"transfer"`
	Matrix    uint16 `json:"matrix"`
	FullRange bool   `json:"full_range"`
}

type v2Edit struct {
	SegmentDurationTicks int64 `json:"segment_duration_ticks"`
	MediaTimeTicks       int64 `json:"media_time_ticks"`
	// Empty keeps the explicit "no media" marker visible in v2 instead of
	// relying on readers to interpret a negative media time.
	Empty bool `json:"empty,omitempty"`
}

func decodeV2(data []byte) (*Manifest, error) {
	var doc v2Document
	if err := decodeStrict(data, &doc); err != nil {
		return nil, clock.Wrap(0, 0, clock.StageManifest, "decode_v2", err)
	}
	m := &Manifest{
		Version:      V2,
		ID:           doc.ID,
		CreatedAt:    doc.CreatedAt,
		QualityFloor: doc.Planning.QualityFloor,
		MaxBitrate:   doc.Planning.MaxBitrate,
		BudgetMs:     doc.Planning.BudgetMs,
	}
	for _, f := range doc.Files {
		mf := MediaFile{
			Path: f.Path, SizeBytes: f.SizeBytes, SHA256: f.SHA256,
			MovieTimescale: f.MovieTimescale,
		}
		for _, t := range f.Tracks {
			track := Track{
				ID: t.ID, Kind: t.Kind, Codec: t.Codec, Timescale: t.Timescale,
				ChannelCount: t.Layout.ChannelCount, SampleRate: t.Layout.SampleRate,
				Width: t.Layout.Width, Height: t.Layout.Height,
				FrameRate: t.Layout.FrameRate, Keyframes: t.Keyframes,
				Segments: t.Segments,
			}
			if t.Layout.Color != nil {
				track.Color = &Color{
					Primaries: t.Layout.Color.Primaries,
					Transfer:  t.Layout.Color.Transfer,
					Matrix:    t.Layout.Color.Matrix,
					FullRange: t.Layout.Color.FullRange,
				}
			}
			for _, e := range t.EditList {
				mediaTime := e.MediaTimeTicks
				if e.Empty && mediaTime >= 0 {
					mediaTime = -1
				}
				track.EditList = append(track.EditList, Edit{
					SegmentDurationTicks: e.SegmentDurationTicks,
					MediaTimeTicks:       mediaTime,
				})
			}
			mf.Tracks = append(mf.Tracks, track)
		}
		m.Files = append(m.Files, mf)
	}
	return m, nil
}

// toDocument converts the neutral manifest into the v2 document without a
// digest; the digest is computed over this canonical form.
func toDocument(m *Manifest) v2Document {
	doc := v2Document{
		Version: string(V2), ID: m.ID, CreatedAt: m.CreatedAt, MigratedFrom: "v1",
		Planning: v2Planning{QualityFloor: m.QualityFloor, MaxBitrate: m.MaxBitrate, BudgetMs: m.BudgetMs},
	}
	for _, f := range m.Files {
		f2 := v2File{Path: f.Path, SizeBytes: f.SizeBytes, SHA256: f.SHA256, MovieTimescale: f.MovieTimescale}
		for _, t := range f.Tracks {
			t2 := v2Track{
				ID: t.ID, Kind: t.Kind, Codec: t.Codec, Timescale: t.Timescale,
			}
			t2.Layout = v2Layout{
				ChannelCount: t.ChannelCount, SampleRate: t.SampleRate,
				Width: t.Width, Height: t.Height, FrameRate: t.FrameRate,
			}
			if t.Color != nil {
				t2.Layout.Color = &v2Color{
					Primaries: t.Color.Primaries, Transfer: t.Color.Transfer,
					Matrix: t.Color.Matrix, FullRange: t.Color.FullRange,
				}
			}
			t2.Keyframes = append([]int{}, t.Keyframes...)
			if t2.Keyframes == nil {
				t2.Keyframes = []int{}
			}
			for _, e := range t.EditList {
				t2.EditList = append(t2.EditList, v2Edit{
					SegmentDurationTicks: e.SegmentDurationTicks,
					MediaTimeTicks:       e.MediaTimeTicks,
					Empty:                e.MediaTimeTicks < 0,
				})
			}
			if t2.EditList == nil {
				t2.EditList = []v2Edit{}
			}
			t2.Segments = append([]Segment{}, t.Segments...)
			if t2.Segments == nil {
				t2.Segments = []Segment{}
			}
			f2.Tracks = append(f2.Tracks, t2)
		}
		if f2.Tracks == nil {
			f2.Tracks = []v2Track{}
		}
		doc.Files = append(doc.Files, f2)
	}
	if doc.Files == nil {
		doc.Files = []v2File{}
	}
	return doc
}

func encodeV2(m *Manifest) ([]byte, error) {
	doc := toDocument(m)
	doc.Digest = ""
	canonical, err := json.Marshal(doc)
	if err != nil {
		return nil, clock.Wrap(0, 0, clock.StageManifest, "encode_v2", err)
	}
	sum := sha256.Sum256(canonical)
	doc.Digest = "sha256:" + hex.EncodeToString(sum[:])
	return marshalDeterministic(doc)
}

// Digest returns the content digest of the manifest in its current version.
func Digest(m *Manifest) (string, error) {
	data, err := Encode(m)
	if err != nil {
		return "", err
	}
	var doc struct {
		Digest string `json:"digest"`
	}
	_ = json.Unmarshal(data, &doc)
	if doc.Digest != "" {
		return doc.Digest, nil
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
