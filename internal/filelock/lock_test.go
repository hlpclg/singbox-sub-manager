package filelock

import (
	"path/filepath"
	"testing"
)

func TestFileLockBasicAndIdempotentUnlock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "test.lock")
	l1 := New(p)
	l2 := New(p)

	if err := l1.TryLock(); err != nil {
		t.Fatalf("l1.TryLock: %v", err)
	}
	if err := l2.TryLock(); err == nil {
		_ = l2.Unlock()
		t.Fatalf("l2.TryLock succeeded while l1 held lock")
	}
	if err := l1.Unlock(); err != nil {
		t.Fatalf("l1.Unlock: %v", err)
	}
	// Repeated unlock is a safe no-op.
	if err := l1.Unlock(); err != nil {
		t.Fatalf("second l1.Unlock: %v", err)
	}
	if err := l2.TryLock(); err != nil {
		t.Fatalf("l2.TryLock after l1.Unlock: %v", err)
	}
	if err := l2.Unlock(); err != nil {
		t.Fatalf("l2.Unlock: %v", err)
	}
}
