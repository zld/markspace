package internal

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// FingerprintSize is the hex-encoded SHA-256 length used everywhere.
const FingerprintSize = sha256.Size * 2

// ContentFingerprint is the SHA-256 of the exact on-disk bytes. Any byte-level
// replacement (even one preserving all parsed fields) changes it, which is the
// signal that evicts parse caches and segment indexes.
func ContentFingerprint(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// MetadataFingerprint hashes a canonical JSON rendering of a metadata value.
// json.Marshal on fixed structs already emits fields in declaration order with
// compact spacing, so equal values always hash equal regardless of map order
// inside (maps are sorted by encoding/json).
func MetadataFingerprint(v any) (string, error) {
	raw, err := json.Marshal(normalize(v))
	if err != nil {
		return "", fmt.Errorf("metadata fingerprint: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// MustMetadataFingerprint panics on marshal failure; valid only for values the
// library itself controls (never for decoded, untrusted input).
func MustMetadataFingerprint(v any) string {
	fp, err := MetadataFingerprint(v)
	if err != nil {
		panic(err)
	}
	return fp
}

// ManifestHash returns the stable SHA-256 of a fully rendered manifest byte
// slice. Repeated scans of the same input must produce the identical hash.
func ManifestHash(canonical []byte) string {
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// CanonicalJSON renders a value deterministically: no HTML escaping, compact
// spacing, sorted map keys (encoding/json sorts maps by key already).
func CanonicalJSON(v any) ([]byte, error) {
	buf := bytes.NewBuffer(nil)
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(normalize(v)); err != nil {
		return nil, err
	}
	// Encode appends a trailing newline; strip it so the hash is about content.
	out := buf.Bytes()
	if n := len(out); n > 0 && out[n-1] == '\n' {
		out = out[:n-1]
	}
	return out, nil
}

// normalize converts typed values through JSON once so that e.g. time.Time or
// json.Marshaler implementations are rendered before hashing; plain structs
// pass through untouched.
func normalize(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return v
	}
	return out
}
