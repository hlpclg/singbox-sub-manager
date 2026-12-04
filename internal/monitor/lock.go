package monitor

import "github.com/hlpclg/singbox-sub-manager/internal/filelock"

// FileLock is an alias for filelock.FileLock, preserving the existing
// internal/monitor public API while eliminating hostlock -> monitor coupling.
type FileLock = filelock.FileLock

// NewFileLock constructs an unlocked FileLock for path.
func NewFileLock(path string) *FileLock {
	return filelock.New(path)
}
