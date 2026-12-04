// Package filelock provides the low-level flock(2) primitive and Linux
// inherited-fd lock verification. It is a leaf package with no internal
// dependencies so monitor, hostlock, backup, and CLI layers can share it
// without dependency cycles.
package filelock

import (
	"fmt"
	"os"
	"sync"
	"syscall"
)

// FileLock is an exclusive non-blocking advisory flock on a file path.
type FileLock struct {
	path string

	mu   sync.Mutex
	file *os.File
}

// New constructs an unlocked FileLock for path.
func New(path string) *FileLock {
	return &FileLock{path: path}
}

// TryLock opens path (creating it with mode 0600 if needed) and attempts a
// non-blocking exclusive flock. On failure no descriptor is kept open.
func (l *FileLock) TryLock() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file != nil {
		return fmt.Errorf("lock already held: %s", l.path)
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return fmt.Errorf("lock failed: %w", err)
	}
	l.file = f
	return nil
}

// Unlock releases the flock and closes the underlying file descriptor.
// Repeated calls are safe no-ops.
func (l *FileLock) Unlock() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	unlockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	closeErr := f.Close()
	if closeErr != nil {
		return closeErr
	}
	return unlockErr
}
