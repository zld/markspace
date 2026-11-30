package container

import (
	"crypto/sha256"
	"encoding/hex"
)

func sha256Raw(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}

func hexEncode(b []byte) string { return hex.EncodeToString(b) }
