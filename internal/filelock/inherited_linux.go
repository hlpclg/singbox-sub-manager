//go:build linux

package filelock

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// InheritedLock wraps an inherited file descriptor whose open file description
// holds an exclusive advisory flock acquired by a parent process.
//
// Releasing an InheritedLock ONLY closes this process's file descriptor and
// NEVER invokes flock(fd, LOCK_UN), so the parent process's lock on the shared
// open file description remains intact if the child exits first.
type InheritedLock struct {
	fd int

	mu       sync.Mutex
	closed   bool
	closeErr error
}

// AdoptInherited verifies that fd is an inherited file descriptor pointing to
// lockPath and holding an exclusive FLOCK WRITE lock on its own open file
// description. It immediately sets FD_CLOEXEC on fd so grandchild processes
// cannot inherit the lock.
//
// If verification fails, fd is NOT closed because the caller may have passed
// an unrelated descriptor (such as stdin/stdout/stderr).
func AdoptInherited(fd int, lockPath string) (*InheritedLock, error) {
	if fd < 0 {
		return nil, fmt.Errorf("filelock: invalid inherited fd %d", fd)
	}
	if lockPath == "" {
		return nil, errors.New("filelock: lock path must not be empty")
	}

	// Step 1: immediately set FD_CLOEXEC so no grandchild can inherit the fd.
	// Save prior flags so a rejected unrelated fd (e.g., stdout) is restored.
	origFlags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	if err != nil {
		return nil, fmt.Errorf("filelock: inspect fd %d: %w", fd, err)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, origFlags|unix.FD_CLOEXEC); err != nil {
		return nil, fmt.Errorf("filelock: set FD_CLOEXEC on fd %d: %w", fd, err)
	}
	restoreFlags := func() {
		_, _ = unix.FcntlInt(uintptr(fd), unix.F_SETFD, origFlags)
	}

	// Step 2: verify fstat(fd) and stat(lockPath) match (dev, ino).
	var fdStat, pathStat unix.Stat_t
	if err := unix.Fstat(fd, &fdStat); err != nil {
		restoreFlags()
		return nil, fmt.Errorf("filelock: fstat fd %d: %w", fd, err)
	}
	if err := unix.Stat(lockPath, &pathStat); err != nil {
		restoreFlags()
		return nil, fmt.Errorf("filelock: stat %s: %w", lockPath, err)
	}
	if fdStat.Dev != pathStat.Dev || fdStat.Ino != pathStat.Ino {
		restoreFlags()
		return nil, fmt.Errorf("filelock: fd %d (dev=%d ino=%d) does not match %s (dev=%d ino=%d)",
			fd, fdStat.Dev, fdStat.Ino, lockPath, pathStat.Dev, pathStat.Ino)
	}

	// Step 3: verify via /proc/self/fdinfo/<fd> that THIS fd's open file
	// description holds an exclusive FLOCK WRITE lock.
	fdinfoPath := fmt.Sprintf("/proc/self/fdinfo/%d", fd)
	hasFlockWrite, err := fdinfoHasFlockWrite(fdinfoPath)
	if err != nil {
		restoreFlags()
		return nil, fmt.Errorf("filelock: read %s: %w", fdinfoPath, err)
	}
	if !hasFlockWrite {
		restoreFlags()
		return nil, fmt.Errorf("filelock: fd %d does not hold an exclusive FLOCK WRITE lock", fd)
	}

	return &InheritedLock{fd: fd}, nil
}

func fdinfoHasFlockWrite(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "lock:") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, "lock:"))
		var hasFlock, hasWrite bool
		for _, tok := range fields {
			switch tok {
			case "FLOCK":
				hasFlock = true
			case "WRITE":
				hasWrite = true
			}
		}
		if hasFlock && hasWrite {
			return true, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return false, err
	}
	return false, nil
}

// Close closes this process's descriptor without calling LOCK_UN.
// Repeated calls are idempotent and return the first close result.
func (l *InheritedLock) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed {
		return l.closeErr
	}
	l.closed = true
	l.closeErr = unix.Close(l.fd)
	return l.closeErr
}

// Unlock implements backup.LockLease by delegating to Close (close-only, never LOCK_UN).
func (l *InheritedLock) Unlock() error {
	return l.Close()
}
