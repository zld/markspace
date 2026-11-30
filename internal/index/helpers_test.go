package index

import (
	"encoding/json"
	"os"
	"testing"
)

// These helpers live in the test file so the production package exposes no
// file-tampering API beyond CorruptBlockForTest, which the demo needs.

func removeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func tamperFile(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(b); i++ {
		if b[i] >= '0' && b[i] <= '9' {
			b[i] = '0' + (b[i]-'0'+1)%10
			break
		}
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// swapEntries rewrites the manifest with entries in reverse order and a
// freshly computed manifest digest, leaving the per-entry chain values as
// committed. Only the chain check can detect this.
func swapEntries(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for i, j := 0, len(m.Entries)-1; i < j; i, j = i+1, j-1 {
		m.Entries[i], m.Entries[j] = m.Entries[j], m.Entries[i]
	}
	m.Digest = manifestDigest(m)
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}
