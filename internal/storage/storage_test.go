package storage_test

import (
	"os"
	"path/filepath"
	"testing"

	"printflow-go/internal/storage"
)

func TestDirSizeSumsFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.bin"), make([]byte, 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.bin"), make([]byte, 250), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := storage.DirSize(dir); got != 350 {
		t.Fatalf("got %d, want 350", got)
	}
}

func TestReconciliationUploadDeleteReupload(t *testing.T) {
	dir := t.TempDir()

	// Write a 600-byte file; CheckQuota(dir, 500, 1000) must FAIL (600+500 > 1000).
	if err := os.WriteFile(filepath.Join(dir, "f.bin"), make([]byte, 600), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := storage.CheckQuota(dir, 500, 1000); err == nil {
		t.Fatal("CheckQuota(500, 1000) with 600 bytes used: want error, got nil")
	}

	// Delete the file; CheckQuota(dir, 500, 1000) must now PASS (0+500 <= 1000).
	if err := os.Remove(filepath.Join(dir, "f.bin")); err != nil {
		t.Fatal(err)
	}
	if err := storage.CheckQuota(dir, 500, 1000); err != nil {
		t.Fatalf("CheckQuota(500, 1000) after delete: want nil, got %v", err)
	}

	// Write the 500-byte file; DirSize == 500.
	if err := os.WriteFile(filepath.Join(dir, "f.bin"), make([]byte, 500), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := storage.DirSize(dir); got != 500 {
		t.Fatalf("got %d, want 500", got)
	}
}
