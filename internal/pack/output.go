// Package pack renders the distributable asset files and their manifest.
// Output is fully deterministic: no wall-clock time, random IDs or map
// iteration order enter the bytes, so identical inputs, parameters and retry
// counts always produce identical output checksums.
package pack

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"relayctl/internal/fault"
)

// Magic prefixes every relay asset so a receiver can recognize the format.
var Magic = [4]byte{'R', 'L', 'Y', '1'}

// Segment describes one half-open byte range of a source contribution.
type Segment struct {
	Source    string `json:"source"`
	StartByte int64  `json:"start_byte"`
	EndByte   int64  `json:"end_byte"` // exclusive
}

// Request is everything needed to render one asset deterministically.
type Request struct {
	NodeKey     string
	TaskKey     string
	Attempts    int
	InputDigest string
	Segments    []Segment
	Payload     []byte // already-determined processing result
	Params      map[string]string
}

// Asset is a rendered output file plus its identity.
type Asset struct {
	NodeKey    string
	Path       string
	SHA256     string
	SizeBytes  int64
	Manifest   Manifest
}

// Manifest is the receiver-facing record traveling node to node.
type Manifest struct {
	NodeKey      string            `json:"node_key"`
	TaskKey      string            `json:"task_key"`
	Attempts     int               `json:"attempts"`
	InputDigest  string            `json:"input_digest"`
	Segments     []Segment         `json:"segments"`
	Params       map[string]string `json:"params"`
	PayloadSum   string            `json:"payload_sha256"`
	Undeliverable bool             `json:"undeliverable,omitempty"`
}

// frame is the binary layout: magic(4) version(1) flags(1) manifestLen(4)
// payloadLen(4) manifest(JSON) payload.
type frameHeader struct {
	ManifestLen uint32
	PayloadLen  uint32
}

// Write renders the asset into outDir. A second call with the same request
// writes byte-identical content (idempotent retries). The manifest embeds the
// payload checksum; the whole-file checksum is returned separately and is
// what receivers verify against the node-to-node record.
func Write(outDir string, req Request) (*Asset, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fault.As(err).At(fault.Location{Component: "pack"})
	}
	payloadSum := sha256.Sum256(req.Payload)
	manifest := Manifest{
		NodeKey: req.NodeKey, TaskKey: req.TaskKey, Attempts: req.Attempts,
		InputDigest: req.InputDigest, Segments: sortedSegments(req.Segments),
		Params: sortedParams(req.Params),
		PayloadSum: hex.EncodeToString(payloadSum[:]),
	}
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, fault.As(err).At(fault.Location{Component: "pack"})
	}
	hdr := make([]byte, 14)
	copy(hdr[0:4], Magic[:])
	hdr[4] = 1 // version
	hdr[5] = 0 // flags
	binary.BigEndian.PutUint32(hdr[6:10], uint32(len(manifestJSON)))
	binary.BigEndian.PutUint32(hdr[10:14], uint32(len(req.Payload)))

	body := make([]byte, 0, len(hdr)+len(manifestJSON)+len(req.Payload))
	body = append(body, hdr...)
	body = append(body, manifestJSON...)
	body = append(body, req.Payload...)
	fileSum := sha256.Sum256(body)

	path := filepath.Join(outDir, req.NodeKey+".rlasset")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		return nil, fault.As(err).At(fault.Location{Component: "pack"})
	}
	return &Asset{
		NodeKey: req.NodeKey, Path: path,
		SHA256: hex.EncodeToString(fileSum[:]), SizeBytes: int64(len(body)),
		Manifest: manifest,
	}, nil
}

// Verify rereads an asset and checks its whole-file SHA-256 and embedded
// payload checksum, returning the parsed manifest.
func Verify(path, wantFileSum string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.As(err).At(fault.Location{Component: "pack"})
	}
	if len(raw) < 14 || !bytes.Equal(raw[0:4], Magic[:]) {
		return nil, fault.New(fault.CodeChecksum, "bad asset magic in %s", path).
			At(fault.Location{Component: "pack"})
	}
	manifestLen := binary.BigEndian.Uint32(raw[6:10])
	payloadLen := binary.BigEndian.Uint32(raw[10:14])
	if int(14+manifestLen+payloadLen) != len(raw) {
		return nil, fault.New(fault.CodeChecksum, "asset length fields inconsistent").
			At(fault.Location{Component: "pack"})
	}
	fileSum := sha256.Sum256(raw)
	if got := hex.EncodeToString(fileSum[:]); got != wantFileSum {
		return nil, fault.New(fault.CodeChecksum,
			"file checksum mismatch: got %s want %s", got, wantFileSum).
			At(fault.Location{Component: "pack"})
	}
	var m Manifest
	if err := json.Unmarshal(raw[14:14+manifestLen], &m); err != nil {
		return nil, fault.As(err).At(fault.Location{Component: "pack"})
	}
	payloadSum := sha256.Sum256(raw[14+manifestLen:])
	if got := hex.EncodeToString(payloadSum[:]); got != m.PayloadSum {
		return nil, fault.New(fault.CodeChecksum, "payload checksum mismatch").
			At(fault.Location{Component: "pack"})
	}
	return &m, nil
}

// MarkUndeliverable writes a manifest flagging a partial result. Downstream
// nodes must refuse to consume an asset carrying this marker.
func MarkUndeliverable(outDir string, req Request) (*Asset, error) {
	a, err := Write(outDir, req)
	if err != nil {
		return nil, err
	}
	a.Manifest.Undeliverable = true
	return a, nil
}

func sortedSegments(in []Segment) []Segment {
	out := append([]Segment(nil), in...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && (out[j-1].Source > out[j].Source ||
			(out[j-1].Source == out[j].Source && out[j-1].StartByte > out[j].StartByte)); j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

func sortedParams(in map[string]string) map[string]string {
	if len(in) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
