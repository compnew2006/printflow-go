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
	if got, err := storage.DirSize(dir); err != nil {
		t.Fatalf("DirSize: %v", err)
	} else if got != 350 {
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
	if got, err := storage.DirSize(dir); err != nil {
		t.Fatalf("DirSize: %v", err)
	} else if got != 500 {
		t.Fatalf("got %d, want 500", got)
	}
}

// TestDirSizeMissingDirReturnsZero pins the missing-dir semantics:
// a directory that does not exist yet counts as 0 bytes, not an error
// (a tenant that has never uploaded anything has nothing stored yet).
func TestDirSizeMissingDirReturnsZero(t *testing.T) {
	got, err := storage.DirSize(filepath.Join(t.TempDir(), "no-such-dir"))
	if err != nil {
		t.Fatalf("DirSize on a missing dir: want nil error, got %v", err)
	}
	if got != 0 {
		t.Fatalf("DirSize on a missing dir = %d, want 0", got)
	}
}

// TestCheckQuotaBoundaryEqualityPasses pins the boundary: used + new
// exactly equal to the limit passes — only strictly over the limit
// is rejected.
func TestCheckQuotaBoundaryEqualityPasses(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.bin"), make([]byte, 500), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := storage.CheckQuota(dir, 500, 1000); err != nil {
		t.Fatalf("CheckQuota(dir, 500, 1000) with 500 bytes used: want nil, got %v", err)
	}
}
