// Package storage accounts tenant storage from real bytes on disk (MT5).
//
// The source of truth is the bytes actually present in the tenant's
// upload directory — no stored counter decides an accept/reject. A
// size_bytes column in an uploads table may exist later as a cache only
// and must never decide an accept/reject: in gowa-unified a
// storage_quota_bytes counter was never decremented on delete, so the
// quota stayed "full" forever. The disk cannot lie — a deleted file
// frees quota immediately because DirSize walks the directory again.
//
// Every error message is Egyptian Arabic and names the limit value,
// mirroring the MT4 limits package's error style.
package storage

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

// DirSize sums the sizes of all files under dir by walking it with
// filepath.WalkDir. It sums the FileInfo.Size() of every regular file
// and skips nothing by name or type — a directory entry contributes
// nothing, because a directory's Size() is filesystem metadata, not
// stored bytes. A missing directory is 0 bytes, not an error: a tenant
// that has never uploaded anything has nothing stored yet. Symlinked
// files contribute 0: WalkDir does not follow symlinks, and a symlink
// entry is not a regular file, so its target's bytes are never counted.
func DirSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	return total, nil
}

// ErrQuotaExceeded marks a storage-quota refusal; the returned error
// carries the Arabic message and errors.Is(err, ErrQuotaExceeded) is
// true, so callers never match Arabic substrings to classify it.
var ErrQuotaExceeded = errors.New("storage quota exceeded")

type quotaError struct{ message string }

func (e *quotaError) Error() string { return e.message }

func (e *quotaError) Is(target error) bool { return target == ErrQuotaExceeded }

// CheckQuota accepts a new upload of newBytes only when the real bytes
// already on disk in dir plus newBytes stay within maxBytes. It rejects
// with an Egyptian Arabic error naming the limit.
func CheckQuota(dir string, newBytes, maxBytes int64) error {
	used, err := DirSize(dir)
	if err != nil {
		return fmt.Errorf("storage: measure storage in %s: %w", dir, err)
	}
	if used+newBytes > maxBytes {
		return &quotaError{message: fmt.Sprintf("وصلت للحد الأقصى لمساحة التخزين (%s) — تواصل مع الإدارة لزيادة الحد", FormatBytes(maxBytes))}
	}
	return nil
}

// FormatBytes renders a byte limit the way the Arabic error messages name
// it: "1 GB", "20 MB", "500 KB", or a plain byte count when it is not a
// round multiple. This is the single copy: limits.CheckFileSize uses it
// as well, so the two packages can never disagree on how a limit is named.
func FormatBytes(n int64) string {
	switch {
	case n%(1<<30) == 0:
		return fmt.Sprintf("%d GB", n>>30)
	case n%(1<<20) == 0:
		return fmt.Sprintf("%d MB", n>>20)
	case n%(1<<10) == 0:
		return fmt.Sprintf("%d KB", n>>10)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
