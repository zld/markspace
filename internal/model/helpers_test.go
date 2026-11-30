package model_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func joinTemp(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join(t.TempDir(), name)
}

func writeFile(path string, b []byte) error {
	return os.WriteFile(path, b, 0o644)
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// flipDigestByte changes one hex character inside the manifest_sha256 JSON
// field while leaving the file syntactically valid JSON.
func flipDigestByte(b []byte) []byte {
	s := string(b)
	marker := "\"manifest_sha256\": \""
	idx := strings.Index(s, marker)
	if idx < 0 {
		panic("manifest marker not found")
	}
	pos := idx + len(marker)
	out := []byte(s)
	if out[pos] == 'a' {
		out[pos] = 'b'
	} else {
		out[pos] = 'a'
	}
	return out
}
