package rtcp

import (
	"crypto/sha256"
	"encoding/hex"
)

// digestOf returns a short, deterministic SHA-256 hex digest used to
// fingerprint the evidence attached to a mapping anomaly.
func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}
