package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
)

// Manifest is the per-product, content-addressed verification document.
// Every field is deterministic for a given (source, mapping, output config)
// triple, so reruns produce byte-identical manifests.
type Manifest struct {
	Version         int             `json:"version"`
	DerivedKey      string          `json:"derived_key"`
	Source          SourceSummary   `json:"source"`
	TargetTimescale uint32          `json:"target_timescale"`
	Rules           []MappingRule   `json:"rules"`
	Output          OutputManifest  `json:"output"`
	Tracks          []TrackResult   `json:"tracks"`
	Samples         []SampleResult  `json:"samples"`
	TimeErrorTicks  int64           `json:"time_error_ticks"`
	ByteError       int64           `json:"byte_error"`
	ManifestSHA256  string          `json:"manifest_sha256"`
}

// OutputManifest describes the published artifact.
type OutputManifest struct {
	FileName string `json:"file_name"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
}

// ManifestName is the fixed on-disk manifest file name inside the out dir.
const ManifestName = "manifest.json"

// BuildManifest assembles a manifest and fills its stable self-digest. The
// digest is computed over every field except ManifestSHA256 itself, using
// canonical JSON encoding (struct field order is deterministic).
func BuildManifest(key, outName string, src SourceSummary, spec *MappingSpec, res *RemuxResult) *Manifest {
	m := &Manifest{
		Version:         1,
		DerivedKey:      key,
		Source:          src,
		TargetTimescale: spec.TargetTimescale,
		Rules:           spec.Rules,
		Output:          OutputManifest{FileName: outName, Size: res.OutputSize, SHA256: res.OutputSHA},
		Tracks:          res.Tracks,
		Samples:         res.Samples,
		TimeErrorTicks:  res.MaxTimeErrorTicks,
		ByteError:       res.ByteError,
	}
	m.ManifestSHA256 = digestManifest(m)
	return m
}

// digestManifest hashes the canonical JSON of m with an empty self-digest.
func digestManifest(m *Manifest) string {
	cp := *m
	cp.ManifestSHA256 = ""
	b, err := json.MarshalIndent(&cp, "", "  ")
	if err != nil {
		panic("model: cannot marshal manifest: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// WriteManifest writes the manifest to dir/ManifestName with a temp-file +
// fsync + atomic rename, mirroring the product publication protocol.
func WriteManifest(dir string, m *Manifest) (string, error) {
	if err := ensureWithinDir(filepath.Join(dir, ManifestName)); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", NewFault(CodeIO, StageCommit, 0, "mkdir manifest: %v", err)
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", NewFault(CodeStateCorrupt, StageCommit, 0, "marshal manifest: %v", err)
	}
	final := filepath.Join(dir, ManifestName)
	tmp, err := os.CreateTemp(dir, ".manifest-*")
	if err != nil {
		return "", NewFault(CodeIO, StageCommit, 0, "create manifest temp: %v", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return "", NewFault(CodeIO, StageCommit, 0, "write manifest: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return "", NewFault(CodeIO, StageCommit, 0, "fsync manifest: %v", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return "", NewFault(CodeIO, StageCommit, 0, "close manifest: %v", err)
	}
	if err := os.Rename(tmpName, final); err != nil {
		os.Remove(tmpName)
		return "", NewFault(CodeIO, StageCommit, 0, "rename manifest: %v", err)
	}
	return final, nil
}

// LoadManifest reads and parses a manifest and re-verifies its self-digest.
func LoadManifest(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, NewFault(CodeIO, StageRecover, 0, "read manifest: %v", err)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, NewFault(CodeStateCorrupt, StageRecover, 0, "parse manifest: %v", err)
	}
	want := digestManifest(&m)
	if want != m.ManifestSHA256 {
		return nil, NewFault(CodeManifestMismatch, StageRecover, 0,
			"manifest self-digest %s != recomputed %s", m.ManifestSHA256, want)
	}
	return &m, nil
}
