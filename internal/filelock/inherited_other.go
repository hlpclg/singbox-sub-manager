//go:build !linux

package filelock

import "errors"

// InheritedLock is a stub on non-Linux platforms. Inherited flock verification
// requires Linux /proc/self/fdinfo and never degrades to an unverified allow.
type InheritedLock struct{}

// AdoptInherited always returns an error on non-Linux platforms.
func AdoptInherited(fd int, lockPath string) (*InheritedLock, error) {
	return nil, errors.New("filelock: inherited flock verification is only supported on Linux")
}

// Close is a no-op stub on non-Linux platforms.
func (l *InheritedLock) Close() error { return nil }

// Unlock is a no-op stub on non-Linux platforms.
func (l *InheritedLock) Unlock() error { return nil }
