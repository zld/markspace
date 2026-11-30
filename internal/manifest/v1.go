// Package manifest reads and writes the versioned release manifest.
//
// A manifest is a JSON document with a mandatory "version" field. Each version
// has a fixed set of known keys; a key that names a required capability but is
// not understood by this adapter is rejected rather than ignored, because
// silently dropping it would publish a resource that is missing promised
// content.
package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"

	"media-check/internal/fault"
)

// Version is the manifest schema version this adapter writes.
const Version = 2

// knownFields maps each supported version to the keys it defines.
var knownFields = map[int]map[string]bool{
	1: {
		"version": true, "codec": true, "timescale": true, "segments": true,
		"keyframes": true, "created": true, "notes": true, "required": true,
	},
	2: {
		"version": true, "codec": true, "timescale": true, "segments": true,
		"keyframes": true, "created": true, "notes": true, "required": true,
		"checks": true, "profile": true, "duration": true,
	},
}

// SegmentDoc is the manifest projection of one segment.
type SegmentDoc struct {
	Index     int    `json:"index"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	Duration  int64  `json:"duration"`
	Timestamp int64  `json:"timestamp"`
	SHA256    string `json:"sha256"`
	Packets   int    `json:"packets"`
}

// Keyframe describes one keyframe entry.
type Keyframe struct {
	UnitIndex int    `json:"unit_index"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	Timestamp int64  `json:"timestamp"`
	SHA256    string `json:"sha256"`
}

// Manifest is a fully decoded current-version manifest.
type Manifest struct {
	Version   int
	Codec     string
	Timescale int
	Profile   string
	Duration  int64
	Segments  []SegmentDoc
	Keyframes []Keyframe
	Checks    map[string]string
	Created   string
	Notes     string
}

// HasKey reports whether a key exists.
func HasKey(m map[string]json.RawMessage, k string) bool {
	_, ok := m[k]
	return ok
}

// Decode parses data, rejecting unknown required fields for the declared
// version. The returned Manifest is the normalized current-version view.
func Decode(data []byte) (*Manifest, error) {
	if len(data) == 0 {
		return nil, fault.New(fault.CodeManifestUnreadable, 0, "empty manifest")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return nil, fault.Wrap(fault.CodeManifestUnreadable, 0, err, "manifest is not a JSON object")
	}
	verRaw, ok := raw["version"]
	if !ok {
		return nil, fault.New(fault.CodeManifestVersion, 0, `missing "version" field`)
	}
	ver, err := strconv.Atoi(string(verRaw))
	if err != nil {
		return nil, fault.New(fault.CodeManifestVersion, 0, "version %s is not an integer", verRaw)
	}
	keys, ok := knownFields[ver]
	if !ok {
		return nil, fault.New(fault.CodeManifestVersion, 0,
			"manifest version %d is not supported (supported: 1, 2)", ver)
	}
	unknown := make([]string, 0)
	for k := range raw {
		if !keys[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fault.New(fault.CodeManifestUnknown, 0,
			"manifest version %d has unknown required fields %v", ver, unknown)
	}
	m := &Manifest{Version: ver, Checks: map[string]string{}}
	if err := m.fill(raw); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manifest) fill(raw map[string]json.RawMessage) error {
	if v, ok := raw["codec"]; ok {
		if err := json.Unmarshal(v, &m.Codec); err != nil {
			return fault.New(fault.CodeManifestInvalid, 0, "codec: %v", err)
		}
	}
	if v, ok := raw["timescale"]; ok {
		if err := json.Unmarshal(v, &m.Timescale); err != nil {
			return fault.New(fault.CodeManifestInvalid, 0, "timescale: %v", err)
		}
	}
	if v, ok := raw["profile"]; ok {
		if err := json.Unmarshal(v, &m.Profile); err != nil {
			return fault.New(fault.CodeManifestInvalid, 0, "profile: %v", err)
		}
	}
	if v, ok := raw["duration"]; ok {
		if err := json.Unmarshal(v, &m.Duration); err != nil {
			return fault.New(fault.CodeManifestInvalid, 0, "duration: %v", err)
		}
	}
	if v, ok := raw["segments"]; ok {
		if err := json.Unmarshal(v, &m.Segments); err != nil {
			return fault.New(fault.CodeManifestInvalid, 0, "segments: %v", err)
		}
	}
	if v, ok := raw["keyframes"]; ok {
		if err := json.Unmarshal(v, &m.Keyframes); err != nil {
			return fault.New(fault.CodeManifestInvalid, 0, "keyframes: %v", err)
		}
	}
	if v, ok := raw["checks"]; ok {
		if err := json.Unmarshal(v, &m.Checks); err != nil {
			return fault.New(fault.CodeManifestInvalid, 0, "checks: %v", err)
		}
	}
	if v, ok := raw["created"]; ok {
		if err := json.Unmarshal(v, &m.Created); err != nil {
			return fault.New(fault.CodeManifestInvalid, 0, "created: %v", err)
		}
	}
	if v, ok := raw["notes"]; ok {
		if err := json.Unmarshal(v, &m.Notes); err != nil {
			return fault.New(fault.CodeManifestInvalid, 0, "notes: %v", err)
		}
	}
	return nil
}

// Encode serializes a current-version manifest. The output is deterministic:
// keys are emitted in struct order and checks are sorted.
func Encode(m *Manifest) ([]byte, error) {
	out := map[string]any{
		"version":   Version,
		"codec":     m.Codec,
		"timescale": m.Timescale,
		"segments":  m.Segments,
		"keyframes": m.Keyframes,
	}
	if m.Profile != "" {
		out["profile"] = m.Profile
	}
	if m.Duration != 0 {
		out["duration"] = m.Duration
	}
	if len(m.Checks) > 0 {
		out["checks"] = m.Checks
	}
	if m.Created != "" {
		out["created"] = m.Created
	}
	if m.Notes != "" {
		out["notes"] = m.Notes
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return nil, fault.Wrap(fault.CodeManifestInvalid, fault.OffsetUnknown, err, "encode manifest")
	}
	return buf.Bytes(), nil
}

// ReadFile reads a manifest from disk.
func ReadFile(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.Wrap(fault.CodeManifestUnreadable, fault.OffsetUnknown, err, "read %s", path)
	}
	return Decode(data)
}

// Valid validates intrinsic invariants of a manifest.
func (m *Manifest) Valid() error {
	if m.Timescale <= 0 {
		return fault.New(fault.CodeManifestInvalid, 0, "timescale %d must be positive", m.Timescale)
	}
	if m.Codec == "" {
		return fault.New(fault.CodeManifestInvalid, 0, "codec is empty")
	}
	prevEnd := int64(-1)
	for i, s := range m.Segments {
		if s.Index != i {
			return fault.New(fault.CodeManifestInvalid, 0,
				"segment %d has index %d", i, s.Index)
		}
		if s.Size <= 0 {
			return fault.New(fault.CodeManifestInvalid, 0, "segment %d has size %d", i, s.Size)
		}
		if s.Offset < prevEnd {
			return fault.New(fault.CodeManifestInvalid, 0,
				"segment %d starts at %d before previous end %d", i, s.Offset, prevEnd)
		}
		prevEnd = s.Offset + s.Size
		if len(s.SHA256) != 64 {
			return fault.New(fault.CodeManifestInvalid, 0,
				"segment %d sha256 is not 64 hex characters", i)
		}
	}
	return nil
}

// WriteFile writes a manifest atomically enough for a single writer: it writes
// a sibling temp file and renames it over the target.
func WriteFile(path string, m *Manifest, perm os.FileMode) error {
	data, err := Encode(m)
	if err != nil {
		return err
	}
	return WriteBytes(path, data, perm)
}

// WriteBytes is WriteFile without encoding.
func WriteBytes(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return fault.Wrap(fault.CodeManifestUnreadable, fault.OffsetUnknown, err, "create %s", tmp)
	}
	if _, err := io.Copy(f, bytes.NewReader(data)); err != nil {
		f.Close()
		os.Remove(tmp)
		return fault.Wrap(fault.CodeManifestUnreadable, fault.OffsetUnknown, err, "write %s", tmp)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return fault.Wrap(fault.CodeManifestUnreadable, fault.OffsetUnknown, err, "sync %s", tmp)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fault.Wrap(fault.CodeManifestUnreadable, fault.OffsetUnknown, err, "close %s", tmp)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fault.Wrap(fault.CodeManifestUnreadable, fault.OffsetUnknown, err, "rename %s", path)
	}
	return nil
}

// Summary is a short human-readable description.
func (m *Manifest) Summary() string {
	return fmt.Sprintf("manifest v%d codec=%s segments=%d keyframes=%d checks=%d",
		m.Version, m.Codec, len(m.Segments), len(m.Keyframes), len(m.Checks))
}
