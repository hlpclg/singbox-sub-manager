//go:build linux

package filelock

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	helperModeEnv = "FILELOCK_TEST_HELPER_MODE"
	helperPathEnv = "FILELOCK_TEST_HELPER_PATH"
	helperFDEnv   = "FILELOCK_TEST_HELPER_FD"
)

func TestMain(m *testing.M) {
	switch os.Getenv(helperModeEnv) {
	case "adopt-and-check-cloexec":
		os.Exit(helperAdoptAndCheckCLOEXEC())
	case "adopt-expect-reject-preserve-flags":
		os.Exit(helperAdoptExpectRejectPreserveFlags())
	case "adopt-concurrent-close":
		os.Exit(helperAdoptConcurrentClose())
	case "grandchild-check-fd":
		os.Exit(helperGrandchildCheckFD())
	case "adopt-and-hold":
		os.Exit(helperAdoptAndHold())
	case "parent-spawns-child":
		os.Exit(helperParentSpawnsChild())
	case "external-holder":
		os.Exit(helperExternalHolder())
	}
	os.Exit(m.Run())
}

func helperFD() (int, error) {
	return strconv.Atoi(os.Getenv(helperFDEnv))
}

// helperAdoptAndCheckCLOEXEC adopts the inherited fd, verifies FD_CLOEXEC is
// set, spawns a grandchild that asserts the fd is not inherited, then closes
// the inherited lock (close-only, no LOCK_UN) and exits.
func helperAdoptAndCheckCLOEXEC() int {
	fd, err := helperFD()
	if err != nil {
		fmt.Fprintln(os.Stderr, "bad fd:", err)
		return 2
	}
	lockPath := os.Getenv(helperPathEnv)
	adopted, err := AdoptInherited(fd, lockPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "adopt failed:", err)
		return 1
	}

	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	if err != nil || (flags&unix.FD_CLOEXEC) == 0 {
		fmt.Fprintf(os.Stderr, "FD_CLOEXEC not set: flags=%#x err=%v\n", flags, err)
		_ = adopted.Close()
		return 3
	}

	// Spawn a grandchild without ExtraFiles; because FD_CLOEXEC is set on fd,
	// fstat(fd) inside the grandchild must fail with EBADF.
	gc := exec.Command(os.Args[0], "-test.run=^$")
	gc.Env = append(os.Environ(),
		helperModeEnv+"=grandchild-check-fd",
		helperFDEnv+"="+strconv.Itoa(fd),
	)
	if out, err := gc.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "grandchild check failed: %v: %s\n", err, string(out))
		_ = adopted.Close()
		return 4
	}

	if err := adopted.Unlock(); err != nil {
		fmt.Fprintln(os.Stderr, "adopted.Unlock:", err)
		return 5
	}
	// Idempotent second call must also succeed.
	if err := adopted.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "second adopted.Close:", err)
		return 6
	}
	fmt.Println("ok")
	return 0
}

// helperAdoptExpectRejectPreserveFlags clears FD_CLOEXEC on fd, verifies
// AdoptInherited rejects it, and asserts F_GETFD is restored to its pre-call
// value.
func helperAdoptExpectRejectPreserveFlags() int {
	fd, err := helperFD()
	if err != nil {
		fmt.Fprintln(os.Stderr, "bad fd:", err)
		return 2
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
		fmt.Fprintln(os.Stderr, "clear flags:", err)
		return 3
	}
	before, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, "get flags before:", err)
		return 4
	}
	if _, err := AdoptInherited(fd, os.Getenv(helperPathEnv)); err == nil {
		fmt.Fprintln(os.Stderr, "AdoptInherited unexpectedly succeeded")
		return 5
	} else {
		fmt.Fprintln(os.Stderr, err)
	}
	after, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, "get flags after:", err)
		return 6
	}
	if after != before {
		fmt.Fprintf(os.Stderr, "F_GETFD changed on rejected fd: before=%#x after=%#x\n", before, after)
		return 7
	}
	return 0
}

// helperAdoptConcurrentClose adopts fd, releases it concurrently from multiple
// goroutines, then opens a new file that reuses the freed fd number and calls
// Close/Unlock again concurrently to prove the reused fd is never closed.
func helperAdoptConcurrentClose() int {
	fd, err := helperFD()
	if err != nil {
		fmt.Fprintln(os.Stderr, "bad fd:", err)
		return 2
	}
	adopted, err := AdoptInherited(fd, os.Getenv(helperPathEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "adopt failed:", err)
		return 1
	}

	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if i%2 == 0 {
				errs <- adopted.Close()
			} else {
				errs <- adopted.Unlock()
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			fmt.Fprintln(os.Stderr, "concurrent close err:", err)
			return 3
		}
	}

	// Prove the inherited fd was actually closed before any new file reuses it.
	var closedSt unix.Stat_t
	if err := unix.Fstat(fd, &closedSt); !errors.Is(err, unix.EBADF) {
		fmt.Fprintf(os.Stderr, "expected EBADF on closed fd %d, got err=%v\n", fd, err)
		return 7
	}

	// Reuse the exact same fd number on a fresh file and verify further
	// concurrent Close/Unlock calls do NOT touch the reused fd.
	fresh, err := os.CreateTemp("", "filelock-reuse-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create temp:", err)
		return 4
	}
	defer os.Remove(fresh.Name())
	defer fresh.Close()
	if int(fresh.Fd()) != fd {
		if err := unix.Dup2(int(fresh.Fd()), fd); err != nil {
			fmt.Fprintln(os.Stderr, "dup2:", err)
			return 5
		}
		defer unix.Close(fd)
	}

	var wg2 sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			_ = adopted.Close()
			_ = adopted.Unlock()
		}()
	}
	wg2.Wait()

	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		fmt.Fprintf(os.Stderr, "reused fd %d was closed by duplicate Close/Unlock: %v\n", fd, err)
		return 6
	}
	fmt.Println("ok")
	return 0
}

func helperGrandchildCheckFD() int {
	fd, err := helperFD()
	if err != nil {
		return 2
	}
	var st unix.Stat_t
	err = unix.Fstat(fd, &st)
	if err == nil {
		fmt.Fprintf(os.Stderr, "grandchild unexpectedly inherited fd %d\n", fd)
		return 1
	}
	return 0
}

// helperAdoptAndHold adopts fd 3, writes "adopted\n" to fd 4 (done/ready pipe),
// blocks reading from stdin (child release pipe), then closes the inherited fd
// and writes "exiting\n" to fd 4 before exiting.
func helperAdoptAndHold() int {
	fd, err := helperFD()
	if err != nil {
		fmt.Fprintln(os.Stderr, "bad fd:", err)
		return 2
	}
	adopted, err := AdoptInherited(fd, os.Getenv(helperPathEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "adopt failed:", err)
		return 1
	}
	statusOut := os.NewFile(4, "child-status")
	defer statusOut.Close()

	if _, err := fmt.Fprintln(statusOut, "adopted"); err != nil {
		return 3
	}
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	_ = adopted.Close()
	_, _ = fmt.Fprintln(statusOut, "released")
	return 0
}

// helperParentSpawnsChild opens and flocks lockPath, spawns a child inheriting
// fd 3 (lock) and fd 4 (child status pipe), forwards child's release pipe as
// child.Stdin (inherited via parent's fd 3), then blocks on its own os.Stdin
// read (a real blocking syscall, never a Go deadlock) until SIGKILLed.
func helperParentSpawnsChild() int {
	lockPath := os.Getenv(helperPathEnv)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "parent open:", err)
		return 1
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Fprintln(os.Stderr, "parent flock:", err)
		return 1
	}

	childReleaseR := os.NewFile(3, "child-release-r")
	childStatusW := os.NewFile(4, "child-status-w")

	child := exec.Command(os.Args[0], "-test.run=^$")
	child.Env = append(os.Environ(),
		helperModeEnv+"=adopt-and-hold",
		helperPathEnv+"="+lockPath,
		helperFDEnv+"=3",
	)
	child.Stdin = childReleaseR
	child.ExtraFiles = []*os.File{f, childStatusW}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "child start:", err)
		return 1
	}
	// Close parent's copies of child-only pipe ends so EOF reflects only the
	// child / test harness.
	_ = childReleaseR.Close()
	_ = childStatusW.Close()

	// Block in a real OS read on parent's own stdin until SIGKILLed.
	var buf [1]byte
	_, _ = os.Stdin.Read(buf[:])
	return 0
}

func helperExternalHolder() int {
	lockPath := os.Getenv(helperPathEnv)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "holder open:", err)
		return 1
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Fprintln(os.Stderr, "holder flock:", err)
		return 1
	}
	fmt.Println("locked")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	return 0
}

func TestAdoptInheritedLock_RejectsInvalidAndClosedFD(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "l1.lock")
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AdoptInherited(-1, lockPath); err == nil {
		t.Fatalf("expected error for negative fd")
	}
	if _, err := AdoptInherited(9999, lockPath); err == nil {
		t.Fatalf("expected error for closed/unopened fd")
	}
	if _, err := AdoptInherited(3, ""); err == nil {
		t.Fatalf("expected error for empty lockPath")
	}
}

func TestAdoptInheritedLock_ValidAndCLOEXEC_NoUnlockOnChildExit(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "l1.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("parent flock: %v", err)
	}

	child := exec.Command(os.Args[0], "-test.run=^$")
	child.Env = append(os.Environ(),
		helperModeEnv+"=adopt-and-check-cloexec",
		helperPathEnv+"="+lockPath,
		helperFDEnv+"=3",
	)
	child.ExtraFiles = []*os.File{f}
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("child failed: %v\n%s", err, string(out))
	}
	if strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("unexpected child output: %q", string(out))
	}

	// Child exited and closed its inherited fd; parent MUST still hold the lock
	// (proving child did NOT call flock(fd, LOCK_UN)).
	thirdParty := New(lockPath)
	if err := thirdParty.TryLock(); err == nil {
		_ = thirdParty.Unlock()
		t.Fatalf("third-party TryLock succeeded after child exit; child must not have called LOCK_UN")
	}

	// Once parent releases, third party can acquire immediately.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatalf("parent unlock: %v", err)
	}
	if err := thirdParty.TryLock(); err != nil {
		t.Fatalf("third-party TryLock after parent unlock: %v", err)
	}
	_ = thirdParty.Unlock()
}

func TestAdoptInheritedLock_ConcurrentCloseOnce(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "l1.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("parent flock: %v", err)
	}

	child := exec.Command(os.Args[0], "-test.run=^$")
	child.Env = append(os.Environ(),
		helperModeEnv+"=adopt-concurrent-close",
		helperPathEnv+"="+lockPath,
		helperFDEnv+"=3",
	)
	child.ExtraFiles = []*os.File{f}
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("concurrent close child failed: %v\n%s", err, string(out))
	}
	if strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("unexpected child output: %q", string(out))
	}
}

func TestAdoptInheritedLock_RejectsUnlockedFDWhileOtherHoldsLock(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "l1.lock")

	// Start an unrelated process that holds the exclusive flock on lockPath.
	holder := exec.Command(os.Args[0], "-test.run=^$")
	holder.Env = append(os.Environ(),
		helperModeEnv+"=external-holder",
		helperPathEnv+"="+lockPath,
	)
	holderIn, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	holderOut, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = holderIn.Close()
		_ = holder.Wait()
	})
	line, err := bufio.NewReader(holderOut).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "locked" {
		t.Fatalf("holder failed to lock: %q err=%v", line, err)
	}

	// Open lockPath WITHOUT locking it and pass that unlocked fd to child;
	// helper also verifies F_GETFD is restored on rejection.
	unlocked, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer unlocked.Close()

	child := exec.Command(os.Args[0], "-test.run=^$")
	child.Env = append(os.Environ(),
		helperModeEnv+"=adopt-expect-reject-preserve-flags",
		helperPathEnv+"="+lockPath,
		helperFDEnv+"=3",
	)
	child.ExtraFiles = []*os.File{unlocked}
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("rejection/flags-preservation helper failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "does not hold an exclusive FLOCK WRITE lock") {
		t.Fatalf("unexpected rejection message: %q", string(out))
	}
}

func TestAdoptInheritedLock_RejectsWrongFile(t *testing.T) {
	dir := t.TempDir()
	lockA := filepath.Join(dir, "a.lock")
	lockB := filepath.Join(dir, "b.lock")
	if err := os.WriteFile(lockB, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fA, err := os.OpenFile(lockA, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer fA.Close()
	if err := syscall.Flock(int(fA.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	child := exec.Command(os.Args[0], "-test.run=^$")
	child.Env = append(os.Environ(),
		helperModeEnv+"=adopt-expect-reject-preserve-flags",
		helperPathEnv+"="+lockB,
		helperFDEnv+"=3",
	)
	child.ExtraFiles = []*os.File{fA}
	out, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("wrong-file rejection/flags-preservation helper failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "does not match") {
		t.Fatalf("unexpected rejection message: %q", string(out))
	}
}

func readLineWithTimeout(r *bufio.Reader, timeout time.Duration) (string, error) {
	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		line, err := r.ReadString('\n')
		ch <- res{line, err}
	}()
	select {
	case out := <-ch:
		return out.line, out.err
	case <-time.After(timeout):
		return "", errors.New("timed out waiting for helper handshake")
	}
}

func TestInheritedLock_SurvivesParentSIGKILL(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "l1.lock")

	// Separate pipes:
	// - parentIn keeps the intermediate parent blocked on a real OS read until SIGKILL.
	// - childRelease releases the child after parent is SIGKILLed (closing W always exits child).
	// - childStatus reports "adopted", then "released", then EOF when child exits.
	childReleaseR, childReleaseW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	childStatusR, childStatusW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = childReleaseW.Close()
		_ = childStatusR.Close()
	})

	parent := exec.Command(os.Args[0], "-test.run=^$")
	parent.Env = append(os.Environ(),
		helperModeEnv+"=parent-spawns-child",
		helperPathEnv+"="+lockPath,
	)
	parentIn, err := parent.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	parent.ExtraFiles = []*os.File{childReleaseR, childStatusW}
	parent.Stderr = os.Stderr
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	_ = childReleaseR.Close()
	_ = childStatusW.Close()
	t.Cleanup(func() {
		_ = parentIn.Close()
		_ = parent.Wait()
	})

	statusReader := bufio.NewReader(childStatusR)
	line, err := readLineWithTimeout(statusReader, 5*time.Second)
	if err != nil || strings.TrimSpace(line) != "adopted" {
		_ = parent.Process.Kill()
		t.Fatalf("child did not report adopted: line=%q err=%v", line, err)
	}

	// SIGKILL the intermediate parent while the child is still holding the
	// inherited fd, and assert the parent died specifically from SIGKILL (not
	// an earlier crash or deadlock).
	if err := parent.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL parent: %v", err)
	}
	waitErr := parent.Wait()
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) {
		t.Fatalf("parent.Wait() = %v, want *exec.ExitError with SIGKILL", waitErr)
	}
	ws, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Fatalf("parent exit status = %v (signaled=%v sig=%v), want SIGKILL", waitErr, ws.Signaled(), ws.Signal())
	}

	// The kernel MUST keep the flock held until the child exits.
	thirdParty := New(lockPath)
	if err := thirdParty.TryLock(); err == nil {
		_ = thirdParty.Unlock()
		t.Fatalf("third-party TryLock succeeded after parent SIGKILL while child was still alive")
	}

	// Release the child and wait with a bounded deadline for it to close the
	// lock and exit (EOF on childStatusR).
	if _, err := childReleaseW.Write([]byte("go\n")); err != nil {
		t.Fatalf("release child: %v", err)
	}
	_ = childReleaseW.Close()

	line, err = readLineWithTimeout(statusReader, 5*time.Second)
	if err != nil || strings.TrimSpace(line) != "released" {
		t.Fatalf("child did not report released: line=%q err=%v", line, err)
	}
	// Wait for child exit (strict io.EOF on status pipe, never a timeout) with a bounded deadline.
	if extra, err := readLineWithTimeout(statusReader, 5*time.Second); !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF on child status pipe, got line=%q err=%v", extra, err)
	}

	// Once the child has closed its inherited fd and exited, the kernel must
	// have released the flock so a third party can acquire it immediately.
	if err := thirdParty.TryLock(); err != nil {
		t.Fatalf("third-party TryLock after child exit: %v", err)
	}
	_ = thirdParty.Unlock()
}
