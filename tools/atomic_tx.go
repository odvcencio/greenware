package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ConflictError reports an optimistic-concurrency mismatch or disappearance on
// a canonical source file during a checked atomic write.
type ConflictError struct {
	Path        string `json:"path"`
	ExpectedSHA string `json:"expected_sha,omitempty"`
	ActualSHA   string `json:"actual_sha,omitempty"`
	Reason      string `json:"reason"`
}

func (e *ConflictError) Error() string {
	if e.ExpectedSHA != "" || e.ActualSHA != "" {
		return fmt.Sprintf("conflict on %s: %s (expected=%s actual=%s)", e.Path, e.Reason, e.ExpectedSHA, e.ActualSHA)
	}
	return fmt.Sprintf("conflict on %s: %s", e.Path, e.Reason)
}

// IsConflict reports whether err wraps a *ConflictError.
func IsConflict(err error) (*ConflictError, bool) {
	var ce *ConflictError
	if errors.As(err, &ce) {
		return ce, true
	}
	return nil, false
}

// SHA256Hex returns the lowercase hex SHA-256 digest of b.
func SHA256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// CanonicalTarget resolves path to its absolute canonical filesystem target,
// following symlinks so cooperating writers lock and atomically rename onto
// the exact same underlying file without breaking symlinks.
func CanonicalTarget(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	// Target does not exist yet: resolve parent directory symlinks instead.
	dir := filepath.Dir(abs)
	if resolvedDir, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Join(resolvedDir, filepath.Base(abs)), nil
	}
	return abs, nil
}

var (
	pathLockMapMu sync.Mutex
	pathLockMap   = map[string]*sync.Mutex{}
)

func getPathMutex(canonical string) *sync.Mutex {
	pathLockMapMu.Lock()
	defer pathLockMapMu.Unlock()
	m := pathLockMap[canonical]
	if m == nil {
		m = &sync.Mutex{}
		pathLockMap[canonical] = m
	}
	return m
}

// WriteFileChecked atomically writes data to the canonical resolved target of
// path while holding both an in-process per-path mutex and a cross-process OS
// file lock from disk-SHA verification through temp-file Sync and Rename.
//
// If expectedSHA is non-empty, the canonical file MUST currently exist and its
// SHA-256 digest MUST equal expectedSHA; otherwise *ConflictError is returned
// and disk contents remain untouched.
func WriteFileChecked(path, expectedSHA string, data []byte) (string, error) {
	target, err := CanonicalTarget(path)
	if err != nil {
		return "", err
	}
	pmu := getPathMutex(target)
	pmu.Lock()
	defer pmu.Unlock()

	unlockOS, err := acquireFileLock(target + ".gw.lock")
	if err != nil {
		return "", fmt.Errorf("lock %s: %w", target, err)
	}
	defer unlockOS()

	mode := os.FileMode(0o644)
	if st, statErr := os.Stat(target); statErr == nil {
		mode = st.Mode().Perm()
	} else if expectedSHA != "" {
		return "", &ConflictError{
			Path:        target,
			ExpectedSHA: expectedSHA,
			Reason:      fmt.Sprintf("file stat failed before save: %v", statErr),
		}
	}

	if expectedSHA != "" {
		cur, rerr := os.ReadFile(target)
		if rerr != nil {
			return "", &ConflictError{
				Path:        target,
				ExpectedSHA: expectedSHA,
				Reason:      fmt.Sprintf("file read failed before save: %v", rerr),
			}
		}
		actualSHA := SHA256Hex(cur)
		if !strings.EqualFold(strings.TrimSpace(expectedSHA), actualSHA) {
			return "", &ConflictError{
				Path:        target,
				ExpectedSHA: expectedSHA,
				ActualSHA:   actualSHA,
				Reason:      "file changed on disk since base snapshot",
			}
		}
	}

	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".gw-tx-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		cleanup()
		return "", err
	}
	return SHA256Hex(data), nil
}
