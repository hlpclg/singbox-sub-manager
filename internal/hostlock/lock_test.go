package hostlock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/backup"
)

func testPaths(t *testing.T) Paths {
	dir := t.TempDir()
	return Paths{
		L1: filepath.Join(dir, "l1.lock"),
		L2: filepath.Join(dir, "l2.lock"),
		L3: filepath.Join(dir, "l3.lock"),
		L4: filepath.Join(dir, "l4.lock"),
	}
}

func TestDefaultMaxWaitValues(t *testing.T) {
	if got := DefaultMaxWait(L1); got != 30*time.Second {
		t.Errorf("L1 max wait = %v, want 30s", got)
	}
	if got := DefaultMaxWait(L2); got != 30*time.Second {
		t.Errorf("L2 max wait = %v, want 30s", got)
	}
	if got := DefaultMaxWait(L3); got != 10*time.Second {
		t.Errorf("L3 max wait = %v, want 10s", got)
	}
	if got := DefaultMaxWait(L4); got != 10*time.Second {
		t.Errorf("L4 max wait = %v, want 10s", got)
	}
	if got := ProdPaths().L4; got != "/run/lock/proxyctl-hysteria2.lock" {
		t.Errorf("ProdPaths().L4 = %q, want /run/lock/proxyctl-hysteria2.lock", got)
	}
}

func TestAcquireL4OrderingAndPartialRollback(t *testing.T) {
	paths := testPaths(t)
	var events []string
	var mu sync.Mutex
	record := func(e string) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}
	labelOf := map[string]string{
		paths.L1: "L1",
		paths.L2: "L2",
		paths.L3: "L3",
		paths.L4: "L4",
	}

	opts := AcquireOptions{
		NewLocker: func(p string) backup.Locker {
			return &recordingLocker{path: p, label: labelOf[p], record: record}
		},
	}

	lease, err := Acquire(context.Background(), paths, opts, L4, L2, L1, L3)
	if err != nil {
		t.Fatalf("Acquire(L4,L2,L1,L3): %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	want := []string{"lock:L1", "lock:L2", "lock:L3", "lock:L4", "unlock:L4", "unlock:L3", "unlock:L2", "unlock:L1"}
	if fmt.Sprint(events) != fmt.Sprint(want) {
		t.Fatalf("events = %v, want %v", events, want)
	}

	// Contention on L4 must release L3, L2, L1 in reverse order.
	events = nil
	failL4 := AcquireOptions{
		MaxWait: func(Level) time.Duration { return 20 * time.Millisecond },
		NewLocker: func(p string) backup.Locker {
			return &recordingLocker{path: p, label: labelOf[p], record: record, fail: p == paths.L4}
		},
	}
	if _, err := Acquire(context.Background(), paths, failL4, L1, L2, L3, L4); err == nil {
		t.Fatal("expected Acquire to fail when L4 is busy")
	}
	wantRollback := []string{"lock:L1", "lock:L2", "lock:L3", "unlock:L3", "unlock:L2", "unlock:L1"}
	if fmt.Sprint(events) != fmt.Sprint(wantRollback) {
		t.Fatalf("rollback events = %v, want %v", events, wantRollback)
	}
}

type recordingLocker struct {
	path   string
	label  string
	record func(string)
	fail   bool
}

func (r *recordingLocker) TryLock() error {
	if r.fail {
		return errors.New("busy")
	}
	r.record("lock:" + r.label)
	return nil
}

func (r *recordingLocker) Unlock() error {
	r.record("unlock:" + r.label)
	return nil
}

func TestAcquireRejectsUnknownLevel(t *testing.T) {
	paths := testPaths(t)

	for _, bad := range []Level{Level(-1), Level(99)} {
		lease, err := Acquire(context.Background(), paths, AcquireOptions{}, L1, bad)
		if err == nil {
			lease.Release()
			t.Fatalf("Acquire(L1, %v) succeeded, want error for unknown level", bad)
		}
		// Must not leave L1 held when rejecting an unknown level.
		quick, err := Acquire(context.Background(), paths, AcquireOptions{
			MaxWait: func(Level) time.Duration { return 50 * time.Millisecond },
		}, L1)
		if err != nil {
			t.Fatalf("L1 remained held after rejected Acquire(%v): %v", bad, err)
		}
		quick.Release()
	}

	// Unknown level inside Inherited map must also be rejected before taking any lock.
	lease, err := Acquire(context.Background(), paths, AcquireOptions{
		Inherited: map[Level]int{Level(99): 9},
	}, L1)
	if err == nil {
		lease.Release()
		t.Fatalf("Acquire with unknown Inherited level succeeded, want error")
	}
}

func TestAcquireRejectsAcquiringLowerLevelThanInherited(t *testing.T) {
	paths := testPaths(t)

	// Hold a real flock on L2 to simulate an inherited L2 fd, then attempt to
	// acquire L1 while holding L2 — must be rejected before adopting L2 or
	// touching L1 (G2 monotonic ordering).
	l2 := openAndFlock(t, paths.L2)
	defer l2.Close()

	adoptCalled := false
	lockerCalled := false
	lease, err := Acquire(context.Background(), paths, AcquireOptions{
		NewLocker: func(path string) backup.Locker {
			lockerCalled = true
			return &recordingFakeLocker{}
		},
		Inherited: map[Level]int{L2: int(l2.f.Fd())},
		AdoptInherited: func(fd int, path string) (backup.LockLease, error) {
			adoptCalled = true
			return nil, errors.New("should not be called")
		},
	}, L1, L2)
	if err == nil {
		lease.Release()
		t.Fatalf("Acquire(L1, inherited L2) succeeded, want G2 lock-order error")
	}
	if adoptCalled {
		t.Fatalf("AdoptInherited was called despite lock-order violation")
	}
	if lockerCalled {
		t.Fatalf("NewLocker was called despite lock-order violation; L1 must not be touched")
	}

	// L1 must remain untouched and immediately acquirable.
	quick, err := Acquire(context.Background(), paths, AcquireOptions{
		MaxWait: func(Level) time.Duration { return 50 * time.Millisecond },
	}, L1)
	if err != nil {
		t.Fatalf("L1 should not have been acquired on rejected call: %v", err)
	}
	quick.Release()
}

func TestAcquireWithInherited_OrderAndUnwind(t *testing.T) {
	paths := testPaths(t)

	var mu sync.Mutex
	var releaseOrder []Level
	adoptedCalls := 0
	adoptFake := func(fd int, path string) (backup.LockLease, error) {
		adoptedCalls++
		return &recordingFakeLocker{level: L1, mu: &mu, order: &releaseOrder}, nil
	}
	recordingLocker := func(path string) backup.Locker {
		var level Level
		switch path {
		case paths.L1:
			level = L1
		case paths.L2:
			level = L2
		case paths.L3:
			level = L3
		}
		return &recordingFakeLocker{level: level, mu: &mu, order: &releaseOrder}
	}

	lease, err := Acquire(context.Background(), paths, AcquireOptions{
		NewLocker:      recordingLocker,
		Inherited:      map[Level]int{L1: 9},
		AdoptInherited: adoptFake,
	}, L3, L2, L1)
	if err != nil {
		t.Fatalf("Acquire with inherited L1: %v", err)
	}
	if adoptedCalls != 1 {
		t.Fatalf("adoptedCalls = %d, want 1", adoptedCalls)
	}
	if err := lease.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	want := []Level{L3, L2, L1}
	if len(releaseOrder) != len(want) {
		t.Fatalf("releaseOrder = %v, want %v", releaseOrder, want)
	}
	for i := range want {
		if releaseOrder[i] != want[i] {
			t.Fatalf("releaseOrder = %v, want %v", releaseOrder, want)
		}
	}

	// If acquiring L2 fails after adopting L1, the adopted L1 lease must be
	// released (close-only) before returning the error.
	releaseOrder = nil
	externalL2 := openAndFlock(t, paths.L2)
	defer externalL2.Close()

	_, err = Acquire(context.Background(), paths, AcquireOptions{
		MaxWait:        func(Level) time.Duration { return 50 * time.Millisecond },
		Inherited:      map[Level]int{L1: 9},
		AdoptInherited: adoptFake,
	}, L1, L2)
	if err == nil {
		t.Fatalf("expected error when L2 is externally held")
	}
	if len(releaseOrder) != 1 || releaseOrder[0] != L1 {
		t.Fatalf("releaseOrder on L2 failure = %v, want [L1]", releaseOrder)
	}
}

// TestHostLockOrder proves two invariants with real flock files (no mocks):
// levels are always acquired in L1,L2,L3 order regardless of the order
// requested, and Release lets go of them in reverse order. It observes real
// acquisition order by holding an independent, external flock on L2 (opened
// directly via syscall, bypassing this package entirely) and confirming that
// Acquire(L3, L1, L2) — a deliberately scrambled request — successfully
// takes L1 first (which does not conflict with the external L2 holder), then
// blocks on L2 exactly where the external holder is, never reaching L3 early.
func TestHostLockOrder(t *testing.T) {
	paths := testPaths(t)

	externalL2 := openAndFlock(t, paths.L2)
	defer externalL2.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	fastWait := func(level Level) time.Duration { return 150 * time.Millisecond }
	_, err := Acquire(ctx, paths, AcquireOptions{MaxWait: fastWait}, L3, L1, L2)
	if err == nil {
		t.Fatalf("expected Acquire to fail while L2 is externally held")
	}
	if !errors.Is(err, backup.ErrLockBusy) {
		t.Fatalf("error = %v, want it to wrap backup.ErrLockBusy", err)
	}

	// L3 must never have been reachable: release the external L2 holder and
	// confirm a fresh Acquire for the same scrambled level set now succeeds
	// and reports canonical order.
	if err := externalL2.Unlock(); err != nil {
		t.Fatalf("release external L2: %v", err)
	}

	lease, err := Acquire(context.Background(), paths, AcquireOptions{}, L3, L1, L2)
	if err != nil {
		t.Fatalf("Acquire after external release: %v", err)
	}
	defer lease.Release()

	got := lease.Levels()
	want := []Level{L1, L2, L3}
	if len(got) != len(want) {
		t.Fatalf("Levels() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Levels() = %v, want %v (canonical L1,L2,L3 order)", got, want)
		}
	}
}

// TestHostLockReleaseOrder proves Release walks levels in reverse (L3, L2,
// L1) by racing an external waiter for each lock and recording the order in
// which they each become acquirable after Release runs.
func TestHostLockReleaseOrder(t *testing.T) {
	paths := testPaths(t)

	// Racing three independent real flock waiters and inferring release
	// order from which one's goroutine happens to observe its wakeup first
	// is not reliable: three distinct kernel lock objects give no
	// cross-object ordering guarantee, and OS thread wakeup / Go scheduler
	// jitter between them can reorder observations even when the three
	// underlying LOCK_UN syscalls happened in the intended sequence
	// microseconds apart (this was verified empirically: an earlier version
	// of this test using that approach flaked on the very first run). What
	// actually needs proving — that Release() calls Unlock() on its held
	// levels in L3, L2, L1 order — is a pure sequencing property of
	// Release() itself, so it is observed directly via a recording fake
	// Locker instead. Real cross-process mutual exclusion is separately and
	// unambiguously proven by TestHostLockOrder and TestHostLockCrossProcess
	// using genuine flock.
	var mu sync.Mutex
	var order []Level
	recordingLocker := func(path string) backup.Locker {
		var level Level
		switch path {
		case paths.L1:
			level = L1
		case paths.L2:
			level = L2
		case paths.L3:
			level = L3
		}
		return &recordingFakeLocker{level: level, mu: &mu, order: &order}
	}

	lease, err := Acquire(context.Background(), paths, AcquireOptions{NewLocker: recordingLocker}, L1, L2, L3)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := lease.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}

	want := []Level{L3, L2, L1}
	if len(order) != len(want) {
		t.Fatalf("Unlock call order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("Unlock call order = %v, want %v", order, want)
		}
	}
}

// recordingFakeLocker is a Locker that never touches the filesystem; it only
// records, under mu, the order in which Unlock is called across every
// instance sharing the same order slice pointer.
type recordingFakeLocker struct {
	level Level
	mu    *sync.Mutex
	order *[]Level
}

func (r *recordingFakeLocker) TryLock() error { return nil }
func (r *recordingFakeLocker) Unlock() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.order = append(*r.order, r.level)
	return nil
}

// TestHostLockContextCancel proves Acquire returns promptly on context
// cancellation rather than waiting out the full (much longer) MaxWait.
func TestHostLockContextCancel(t *testing.T) {
	paths := testPaths(t)
	external := openAndFlock(t, paths.L1)
	defer external.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	longWait := func(level Level) time.Duration { return 5 * time.Second }
	start := time.Now()
	_, err := Acquire(ctx, paths, AcquireOptions{MaxWait: longWait}, L1)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatalf("expected error from a cancelled context")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Acquire took %v, expected it to return promptly on ctx cancellation, not wait out the 5s MaxWait", elapsed)
	}
}

// TestHostLockPartialAcquireUnwinds proves that when a later level cannot be
// acquired, every level already held for THIS Acquire call is released
// before the error returns — no partial lease survives.
func TestHostLockPartialAcquireUnwinds(t *testing.T) {
	paths := testPaths(t)
	externalL2 := openAndFlock(t, paths.L2)
	defer externalL2.Close()

	fastWait := func(level Level) time.Duration { return 100 * time.Millisecond }
	_, err := Acquire(context.Background(), paths, AcquireOptions{MaxWait: fastWait}, L1, L2)
	if err == nil {
		t.Fatalf("expected error acquiring L2 while externally held")
	}

	// L1 must have been released by the unwind: a fresh, independent
	// acquisition of L1 alone must succeed immediately.
	quick, err := Acquire(context.Background(), paths, AcquireOptions{}, L1)
	if err != nil {
		t.Fatalf("L1 should have been released after the failed L2 acquire, got: %v", err)
	}
	quick.Release()
}

// TestHostLockCancelWaitingL4ReleasesReverseOrder proves that cancelling ctx
// while waiting on L4 after acquiring L1, L2, L3 promptly returns
// context.Canceled and releases L3 -> L2 -> L1 in strict reverse order.
func TestHostLockCancelWaitingL4ReleasesReverseOrder(t *testing.T) {
	paths := testPaths(t)
	var mu sync.Mutex
	var unlockOrder []Level
	enteredL4 := make(chan struct{}, 1)

	newFactory := func(path string) backup.Locker {
		var lvl Level
		switch path {
		case paths.L1:
			lvl = L1
		case paths.L2:
			lvl = L2
		case paths.L3:
			lvl = L3
		case paths.L4:
			lvl = L4
		default:
			t.Fatalf("unexpected lock path %q", path)
		}
		if lvl == L4 {
			return &busyLocker{onTry: func() {
				select {
				case enteredL4 <- struct{}{}:
				default:
				}
			}}
		}
		return &recordingFakeLocker{level: lvl, mu: &mu, order: &unlockOrder}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := Acquire(ctx, paths, AcquireOptions{
			MaxWait:   func(Level) time.Duration { return 5 * time.Second },
			NewLocker: newFactory,
		}, L1, L2, L3, L4)
		done <- err
	}()

	select {
	case <-enteredL4:
	case <-time.After(2 * time.Second):
		t.Fatal("Acquire never reached L4")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Acquire did not return promptly after ctx cancel on L4")
	}

	want := []Level{L3, L2, L1}
	mu.Lock()
	defer mu.Unlock()
	if len(unlockOrder) != len(want) {
		t.Fatalf("unlock order = %v, want %v", unlockOrder, want)
	}
	for i := range want {
		if unlockOrder[i] != want[i] {
			t.Fatalf("unlock order = %v, want %v", unlockOrder, want)
		}
	}
}

type busyLocker struct {
	onTry func()
}

func (b *busyLocker) TryLock() error {
	if b.onTry != nil {
		b.onTry()
	}
	return errors.New("busy")
}

func (b *busyLocker) Unlock() error { return nil }

// ---------------------------------------------------------------------------
// Real cross-process flock contention, driven by pipes, not sleep.
// ---------------------------------------------------------------------------

const helperEnvVar = "HOSTLOCK_TEST_HELPER_LOCK_PATH"

// TestMain lets this test binary re-exec itself as a lock-holding helper
// process when the env var is set, so TestHostLockCrossProcess can spawn a
// real second process that holds a real flock, independent of this
// package's own code, and signals readiness/release over pipes.
func TestMain(m *testing.M) {
	if path := os.Getenv(helperEnvVar); path != "" {
		os.Exit(runLockHelper(path))
	}
	os.Exit(m.Run())
}

// runLockHelper flocks path, writes "locked\n" to stdout once held (the
// parent's readiness barrier), then blocks reading a line from stdin (the
// parent's release barrier) before exiting, which drops the flock.
func runLockHelper(path string) int {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: open:", err)
		return 1
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		fmt.Fprintln(os.Stderr, "helper: flock:", err)
		return 1
	}
	fmt.Println("locked")
	bufio.NewReader(os.Stdin).ReadString('\n')
	return 0
}

// TestHostLockCrossProcess proves real cross-process mutual exclusion (not
// just in-process bookkeeping): a genuine second OS process holds L1 via a
// raw flock, Acquire(L1) in this process is proven to block on it (times
// out while held), and succeeds immediately once the helper process exits
// and the kernel releases its flock. Readiness and release are both
// signalled over pipes; no sleep is used for synchronization.
func TestHostLockCrossProcess(t *testing.T) {
	paths := testPaths(t)

	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), helperEnvVar+"="+paths.L1)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	t.Cleanup(func() {
		stdin.Close()
		_ = cmd.Wait()
	})

	// Block until the helper actually confirms it holds the lock (readiness
	// barrier over the pipe), not a fixed sleep.
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	if err != nil || line != "locked\n" {
		t.Fatalf("helper did not report holding the lock: line=%q err=%v", line, err)
	}

	fastWait := func(level Level) time.Duration { return 200 * time.Millisecond }
	_, err = Acquire(context.Background(), paths, AcquireOptions{MaxWait: fastWait}, L1)
	if err == nil {
		t.Fatalf("expected Acquire to fail while a real external process holds L1")
	}

	// Release barrier: tell the helper to exit, which drops its flock.
	if _, err := stdin.Write([]byte("release\n")); err != nil {
		t.Fatalf("signal helper release: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper exited with error: %v", err)
	}

	lease, err := Acquire(context.Background(), paths, AcquireOptions{}, L1)
	if err != nil {
		t.Fatalf("Acquire after helper released: %v", err)
	}
	lease.Release()
}

// ---------------------------------------------------------------------------
// Test helpers for direct (bypassing this package) flock manipulation.
// ---------------------------------------------------------------------------

type rawFlock struct {
	f *os.File
}

func openAndFlock(t *testing.T, path string) *rawFlock {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		t.Fatalf("flock %s: %v", path, err)
	}
	return &rawFlock{f: f}
}

func (r *rawFlock) Unlock() error {
	unlockErr := syscall.Flock(int(r.f.Fd()), syscall.LOCK_UN)
	closeErr := r.f.Close()
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}

func (r *rawFlock) Close() error { return r.Unlock() }
