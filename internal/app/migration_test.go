package app

import (
	"path/filepath"
	"testing"
)

func TestDemoMigrationSuccessAndRollback(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "migrate-ok")
	if err := DemoMigration(dir, false); err != nil {
		t.Fatalf("successful migration demo failed: %v", err)
	}
}

func TestDemoMigrationFailureKeepsPointer(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "migrate-fail")
	if err := DemoMigration(dir, true); err != nil {
		t.Fatalf("failed-migration demo must prove pointer stability, got: %v", err)
	}
}
