// Package index builds content digests for media assets and keeps a local
// on-disk index of previously confirmed results. A digest records both the
// media payload hash and the packaging structure hash: an asset is reused
// only when BOTH are unchanged, so a re-mux with identical samples still
// invalidates the asset while untouched assets keep their prior result.
package index

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"continuity/internal/probe"
)

// Digest is the combined content/structure identity of one asset.
type Digest struct {
	Path       string `json:"path"`
	Payload    string `json:"payload"`
	Structure  string `json:"structure"`
	Size       int64  `json:"size"`
	ModTimeNS  int64  `json:"mod_time_ns"`
}

// Result is the confirmed computation output cached for one asset. It is
// reused verbatim when the digest matches on a later run.
type Result struct {
	Digest Digest `json:"digest"`
	// Output is the deterministic per-asset continuity output. Only its
	// presence matters for reuse; its bytes feed the run-level SHA-256.
	Output []byte `json:"output"`
}

// Compute hashes a probed fingerprint together with file metadata into a
// stable digest keyed by the asset-relative path.
func Compute(relPath string, fp *probe.Fingerprint, size, modTimeNS int64) Digest {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%s|%d|%d", relPath, fp.Payload, fp.Structure, size, modTimeNS)
	return Digest{
		Path:      relPath,
		Payload:   fp.Payload,
		Structure: fp.Structure,
		Size:      size,
		ModTimeNS: modTimeNS,
	}
}

// Key returns the stable map key for a digest (its asset-relative path).
func (d Digest) Key() string { return d.Path }

// Equal reports whether two digests describe the same content and the
// same packaging. Metadata differences alone still count as a change so
// that replaced files are never silently reused.
func (d Digest) Equal(other Digest) bool {
	return d.Path == other.Path &&
		d.Payload == other.Payload &&
		d.Structure == other.Structure &&
		d.Size == other.Size &&
		d.ModTimeNS == other.ModTimeNS
}

// Hash renders the digest as a hex SHA-256 of its canonical string form.
func (d Digest) Hash() string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d|%d",
		d.Path, d.Payload, d.Structure, d.Size, d.ModTimeNS)))
	return hex.EncodeToString(h[:])
}
