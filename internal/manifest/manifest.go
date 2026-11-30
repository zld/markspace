// Package manifest models the media checklist (manifest) in two schema
// versions and adapts between them. The checklist references local files
// only; every path is confined before use.
package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"medialab/internal/clock"
)

// Version identifies a manifest schema.
type Version string

const (
	V1 Version = "v1"
	V2 Version = "v2"
)

// ErrUnsupportedVersion signals a manifest whose schema is unknown.
var ErrUnsupportedVersion = errors.New("unsupported manifest version")

// Raw is the shared envelope read before deciding which schema to apply.
type Raw struct {
	Version string `json:"version"`
}

// RTPExternal carries one RTP header extension observed for a segment. The
// payload is base64 in JSON; it is parsed with pion/rtp by the planner.
type RTPExternal struct {
	// ID is the RTP header extension id.
	ID uint8 `json:"id"`
	// Payload is base64-encoded extension data.
	Payload string `json:"payload"`
	// Timestamp is the RTP timestamp of the packet carrying the extension.
	Timestamp uint32 `json:"timestamp"`
	// SSRC identifies the source stream.
	SSRC uint32 `json:"ssrc"`
}

// Segment is one indexed media segment in a manifest.
type Segment struct {
	// Name is the logical segment name (unique within a track).
	Name string `json:"name"`
	// StartProgramTicks is the program start in movie timescale ticks.
	StartProgramTicks int64 `json:"start_program_ticks"`
	// MediaTimeTicks is the media start in track ticks.
	MediaTimeTicks int64 `json:"media_time_ticks"`
	// DurationTicks is the segment duration in track ticks.
	DurationTicks int64 `json:"duration_ticks"`
	// SHA256 is the expected digest of the segment bytes (hex).
	SHA256 string `json:"sha256"`
	// RTP carries optional RTP header-extension data associated with the
	// segment, used to validate manifest-to-stream associations.
	RTP *RTPExternal `json:"rtp,omitempty"`
	// KeyframeSample is the decode-order index of the segment's opening
	// random-access sample, when the segment starts at one.
	KeyframeSample *int `json:"keyframe_sample,omitempty"`
}

// Track is one track's entry in a manifest.
type Track struct {
	ID           uint32 `json:"id"`
	Kind         string `json:"kind"`
	Codec        string `json:"codec"`
	Timescale    uint32 `json:"timescale"`
	ChannelCount uint16 `json:"channel_count,omitempty"`
	SampleRate   uint32 `json:"sample_rate,omitempty"`
	Width        uint32 `json:"width,omitempty"`
	Height       uint32 `json:"height,omitempty"`
	FrameRate    string `json:"frame_rate,omitempty"`
	Color        *Color `json:"color,omitempty"`
	// Keyframes lists decodable random-access sample indices (decode order).
	Keyframes []int `json:"keyframes"`
	// EditList preserves every edit entry including empty (media_time = -1).
	EditList []Edit    `json:"edit_list"`
	Segments []Segment `json:"segments"`
}

// Color is nclx colour metadata in a manifest.
type Color struct {
	Primaries uint16 `json:"primaries"`
	Transfer  uint16 `json:"transfer"`
	Matrix    uint16 `json:"matrix"`
	FullRange bool   `json:"full_range"`
}

// Edit is one edit-list entry in movie timescale ticks.
type Edit struct {
	SegmentDurationTicks int64 `json:"segment_duration_ticks"`
	MediaTimeTicks       int64 `json:"media_time_ticks"`
}

// MediaFile is a referenced local media file.
type MediaFile struct {
	// Path is relative to the manifest directory and must not escape it.
	Path           string  `json:"path"`
	SizeBytes      int64   `json:"size_bytes"`
	SHA256         string  `json:"sha256"`
	MovieTimescale uint32  `json:"movie_timescale"`
	Tracks         []Track `json:"tracks"`
}

// Manifest is the schema-neutral in-memory checklist. V1 and V2 both
// decode into it; only the field layout on disk differs.
type Manifest struct {
	Version   Version `json:"-"`
	ID        string  `json:"id"`
	CreatedAt string  `json:"created_at"`
	// QualityFloor and MaxBitrate are planning inputs carried by the
	// manifest; they are optional in v1 and required in v2.
	QualityFloor float64     `json:"quality_floor,omitempty"`
	MaxBitrate   int64       `json:"max_bitrate,omitempty"`
	BudgetMs     int64       `json:"budget_ms,omitempty"`
	Files        []MediaFile `json:"files"`
}

// Decode reads a manifest of either version from data. It rejects unknown
// schemas and trailing JSON rather than guessing.
func Decode(data []byte) (*Manifest, error) {
	var raw Raw
	// The envelope only needs the version field; unknown fields are checked
	// by the version-specific strict decode below.
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, clock.Wrap(0, 0, clock.StageManifest, "decode", err)
	}
	switch Version(strings.ToLower(raw.Version)) {
	case V1:
		return decodeV1(data)
	case V2:
		return decodeV2(data)
	case "":
		return nil, clock.Wrap(0, 0, clock.StageManifest, "decode",
			fmt.Errorf("%w: missing version", ErrUnsupportedVersion))
	default:
		return nil, clock.Wrap(0, 0, clock.StageManifest, "decode",
			fmt.Errorf("%w: %q", ErrUnsupportedVersion, raw.Version))
	}
}

// decodeStrict decodes one complete JSON document, rejecting unknown fields
// and trailing data.
func decodeStrict(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after JSON document")
	}
	return nil
}

// Load reads and decodes a manifest file. Referenced media paths are
// validated against the manifest's own directory but not opened here.
func Load(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, clock.Wrap(0, 0, clock.StageManifest, "load", err)
	}
	m, err := Decode(data)
	if err != nil {
		return nil, err
	}
	for i := range m.Files {
		rel := m.Files[i].Path
		if strings.TrimSpace(rel) == "" {
			return nil, clock.Wrap(0, 0, clock.StageManifest, "load",
				fmt.Errorf("file %d has an empty path", i))
		}
		if filepath.IsAbs(rel) {
			return nil, clock.Wrap(0, 0, clock.StageManifest, "load",
				fmt.Errorf("file %d path %q must be relative", i, rel))
		}
		clean := filepath.Clean(rel)
		if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, clock.Wrap(0, 0, clock.StageManifest, "load",
				fmt.Errorf("file %d path %q escapes the manifest directory", i, rel))
		}
	}
	return m, nil
}

// Encode serializes the manifest in its own version.
func Encode(m *Manifest) ([]byte, error) {
	switch m.Version {
	case V1:
		return encodeV1(m)
	case V2:
		return encodeV2(m)
	default:
		return nil, clock.Wrap(0, 0, clock.StageManifest, "encode",
			fmt.Errorf("%w: %q", ErrUnsupportedVersion, m.Version))
	}
}

// WriteFile writes the manifest atomically: it stages a sibling temp file,
// fsyncs it, then renames over the target.
func WriteFile(path string, m *Manifest) error {
	data, err := Encode(m)
	if err != nil {
		return err
	}
	return WriteBytesAtomic(path, data)
}

// WriteBytesAtomic writes data to path via rename, so a crash leaves
// either the old file or the complete new one.
func WriteBytesAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return clock.Wrap(0, 0, clock.StageManifest, "write", err)
	}
	tmp, err := os.CreateTemp(dir, ".manifest-*.tmp")
	if err != nil {
		return clock.Wrap(0, 0, clock.StageManifest, "write", err)
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
		return clock.Wrap(0, 0, clock.StageManifest, "write", err)
	}
	if err := tmp.Sync(); err != nil {
		return clock.Wrap(0, 0, clock.StageManifest, "write", err)
	}
	if err := tmp.Close(); err != nil {
		return clock.Wrap(0, 0, clock.StageManifest, "write", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return clock.Wrap(0, 0, clock.StageManifest, "write", err)
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return nil // best effort; rename already succeeded
	}
	defer d.Close()
	_ = d.Sync()
	return nil
}

// CopyJSON reads a JSON document and re-encodes it for debugging output.
func CopyJSON(w io.Writer, m *Manifest) error {
	data, err := Encode(m)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}
