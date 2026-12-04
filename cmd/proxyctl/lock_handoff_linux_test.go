//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/backup"
	"github.com/hlpclg/singbox-sub-manager/internal/filelock"
	"github.com/hlpclg/singbox-sub-manager/internal/hostlock"
	"github.com/hlpclg/singbox-sub-manager/internal/nodes"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/render"
)

const (
	handoffHelperModeEnv   = "PROXYCTL_HANDOFF_HELPER_MODE"
	handoffHelperDirEnv    = "PROXYCTL_HANDOFF_HELPER_DIR"
	handoffHelperHoldEnv   = "PROXYCTL_HANDOFF_HOLD_DURING_WRITE"
	handoffHelperUnlockEnv = "PROXYCTL_HANDOFF_UNLOCK_FD"
)

func TestMain(m *testing.M) {
	switch os.Getenv(handoffHelperModeEnv) {
	case "restore-parent":
		os.Exit(helperRestoreParent())
	case "restore-child":
		os.Exit(helperRestoreChild())
	case "merge-parent":
		os.Exit(helperMergeParent())
	case "merge-child":
		os.Exit(helperMergeChild())
	case "external-l1-holder":
		os.Exit(helperExternalLockHolder())
	}
	os.Exit(m.Run())
}

func helperExternalLockHolder() int {
	lockPath := filepath.Join(os.Getenv(handoffHelperDirEnv), "l1.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("locked")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	return 0
}

// helperRestoreParent holds real L1 on fd 3, spawns restore-child inheriting
// fd 3 (L1) and fd 4 (status pipe) with stdin = childReleaseR, then blocks on
// its own os.Stdin until SIGKILLed (or released).
func helperRestoreParent() int {
	dir := os.Getenv(handoffHelperDirEnv)
	l1Path := filepath.Join(dir, "l1.lock")
	f, err := os.OpenFile(l1Path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if os.Getenv(handoffHelperUnlockEnv) == "" {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}

	childReleaseR := os.NewFile(3, "child-release-r")
	childStatusW := os.NewFile(4, "child-status-w")

	child := exec.Command(os.Args[0], "-test.run=^$")
	child.Env = append(os.Environ(),
		handoffHelperModeEnv+"=restore-child",
		handoffHelperDirEnv+"="+dir,
	)
	child.Stdin = childReleaseR
	child.ExtraFiles = []*os.File{f, childStatusW}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = childReleaseR.Close()
	_ = childStatusW.Close()

	var buf [1]byte
	_, _ = os.Stdin.Read(buf[:])
	return 0
}

// helperRestoreChild runs real cmdRestore with --l1-fd=3 against real L1/L2/L3
// flock files. When PROXYCTL_HANDOFF_HOLD_DURING_WRITE=1, it signals "writing"
// on fd 4 inside the restore callback (while holding L1->L2->L3) and waits on
// stdin so the test can deterministically SIGKILL the parent mid-write.
func helperRestoreChild() int {
	dir := os.Getenv(handoffHelperDirEnv)
	statusOut := os.NewFile(4, "child-status")
	defer statusOut.Close()

	l1Path := filepath.Join(dir, "l1.lock")
	l2Path := filepath.Join(dir, "l2.lock")
	l3Path := filepath.Join(dir, "l3.lock")
	targetFile := filepath.Join(dir, "restored.txt")

	newBackupEnv = func() backupEnv {
		return backupEnv{
			destRoot:     dir,
			snapshotRoot: filepath.Join(dir, "snaps"),
			lockPaths:    hostlock.Paths{L1: l1Path, L2: l2Path, L3: l3Path},
			newL1Lock:    func() backup.Locker { return filelock.New(l1Path) },
			newLock:      func() backup.Locker { return filelock.New(l2Path) },
			newL3Lock:    func() backup.Locker { return filelock.New(l3Path) },
			adoptL1: func(fd int, path string) (backup.LockLease, error) {
				return filelock.AdoptInherited(fd, path)
			},
			lockRetryInterval: 20 * time.Millisecond,
			l1MaxWait:         200 * time.Millisecond,
			lockMaxWait:       200 * time.Millisecond,
			l3MaxWait:         200 * time.Millisecond,
			restore: func(ctx context.Context, archive string, opts backup.RestoreOptions) (backup.Result, error) {
				if os.Getenv(handoffHelperHoldEnv) == "1" {
					fmt.Fprintln(statusOut, "writing")
					_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
				}
				if err := os.WriteFile(targetFile, []byte("restored-ok"), 0o600); err != nil {
					return backup.Result{}, err
				}
				return backup.Result{Restored: []string{"restored.txt"}}, nil
			},
			cleanup: func(context.Context, *backup.RollbackSnapshot) error { return nil },
			realityRoots: realitynode.Roots{
				SystemdUnit:   filepath.Join(dir, "no-unit"),
				ConfigDir:     filepath.Join(dir, "no-cfg"),
				StateDir:      filepath.Join(dir, "no-state"),
				BinDir:        filepath.Join(dir, "no-bin"),
				TxnDir:        filepath.Join(dir, "no-txn"),
				TombstoneGlob: filepath.Join(dir, "no-tomb-*"),
			},
			realityFS:       realitynode.OSStateFS(),
			publishTxnDir:   filepath.Join(dir, "no-pub"),
			publishTombGlob: filepath.Join(dir, "no-ptomb-*"),
		}
	}

	var stdout, stderr bytes.Buffer
	code := cmdRestore([]string{filepath.Join(dir, "archive.tar.gz"), "--no-restart", "--l1-fd=3"}, &stdout, &stderr)
	fmt.Fprintf(statusOut, "exit %d\n", code)
	if stderr.Len() > 0 {
		fmt.Fprint(os.Stderr, stderr.String())
	}
	return code
}

func helperMergeParent() int {
	dir := os.Getenv(handoffHelperDirEnv)
	l1Path := filepath.Join(dir, "l1.lock")
	l2Path := filepath.Join(dir, "l2.lock")
	f1, err := os.OpenFile(l1Path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	f2, err := os.OpenFile(l2Path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if os.Getenv(handoffHelperUnlockEnv) == "" {
		if err := syscall.Flock(int(f1.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := syscall.Flock(int(f2.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}

	childReleaseR := os.NewFile(3, "child-release-r")
	childStatusW := os.NewFile(4, "child-status-w")

	child := exec.Command(os.Args[0], "-test.run=^$")
	child.Env = append(os.Environ(),
		handoffHelperModeEnv+"=merge-child",
		handoffHelperDirEnv+"="+dir,
	)
	child.Stdin = childReleaseR
	// fd 3 = f1 (L1), fd 4 = f2 (L2), fd 5 = childStatusW
	child.ExtraFiles = []*os.File{f1, f2, childStatusW}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = childReleaseR.Close()
	_ = childStatusW.Close()

	var buf [1]byte
	_, _ = os.Stdin.Read(buf[:])
	return 0
}

func helperMergeChild() int {
	dir := os.Getenv(handoffHelperDirEnv)
	statusOut := os.NewFile(5, "child-status")
	defer statusOut.Close()

	l1Path := filepath.Join(dir, "l1.lock")
	l2Path := filepath.Join(dir, "l2.lock")
	subRoot := filepath.Join(dir, "subroot")
	nodesPath := filepath.Join(dir, "nodes.conf")
	outDir := filepath.Join(subRoot, "tok1234567890abcd")

	newMergeLockEnv = func() mergeLockEnv {
		return mergeLockEnv{
			subRoot: subRoot,
			lockPaths: hostlock.Paths{
				L1: l1Path,
				L2: l2Path,
			},
			acquire: hostlock.Acquire,
			write: func(out string, ns []nodes.Node) error {
				if os.Getenv(handoffHelperHoldEnv) == "1" {
					// Barrier inside the actual write phase while child holds
					// adopted L1 & L2, so parent SIGKILL happens mid-write.
					fmt.Fprintln(statusOut, "writing")
					_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
				}
				return render.Write(out, ns)
			},
			publishTxnDir:   filepath.Join(dir, "no-pub"),
			publishTombGlob: filepath.Join(dir, "no-ptomb-*"),
		}
	}

	var stdout, stderr bytes.Buffer
	code := cmdMerge([]string{"--l1-fd=3", "--l2-fd=4", "--nodes", nodesPath, "--output", outDir}, &stdout, &stderr)
	fmt.Fprintf(statusOut, "exit %d\n", code)
	if stderr.Len() > 0 {
		fmt.Fprint(os.Stderr, stderr.String())
	}
	return code
}

func readLineBounded(r *bufio.Reader, timeout time.Duration) (string, error) {
	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		l, e := r.ReadString('\n')
		ch <- res{l, e}
	}()
	select {
	case out := <-ch:
		return out.line, out.err
	case <-time.After(timeout):
		return "", errors.New("timed out waiting for helper")
	}
}

func TestCmdRestore_RealFlockSIGKILLAndParentKeep(t *testing.T) {
	t.Run("parent SIGKILL mid-write keeps L1 held until child exits", func(t *testing.T) {
		dir := t.TempDir()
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
			handoffHelperModeEnv+"=restore-parent",
			handoffHelperDirEnv+"="+dir,
			handoffHelperHoldEnv+"=1",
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

		sr := bufio.NewReader(childStatusR)
		line, err := readLineBounded(sr, 5*time.Second)
		if err != nil || strings.TrimSpace(line) != "writing" {
			_ = parent.Process.Kill()
			t.Fatalf("child did not reach write barrier: line=%q err=%v", line, err)
		}

		if err := parent.Process.Signal(syscall.SIGKILL); err != nil {
			t.Fatalf("SIGKILL parent: %v", err)
		}
		waitErr := parent.Wait()
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			t.Fatalf("parent.Wait() = %v, want SIGKILL", waitErr)
		}
		ws, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
			t.Fatalf("parent status = %v, want SIGKILL", waitErr)
		}

		// Third party must fail with EWOULDBLOCK on L1 while child is still writing.
		third := filelock.New(filepath.Join(dir, "l1.lock"))
		if err := third.TryLock(); !errors.Is(err, syscall.EWOULDBLOCK) {
			if err == nil {
				_ = third.Unlock()
			}
			t.Fatalf("third-party TryLock(L1) = %v, want EWOULDBLOCK mid-write after parent SIGKILL", err)
		}

		// Release child to finish writing and exit.
		_, _ = childReleaseW.Write([]byte("go\n"))
		_ = childReleaseW.Close()

		line, err = readLineBounded(sr, 5*time.Second)
		if err != nil || strings.TrimSpace(line) != "exit 0" {
			t.Fatalf("child exit = %q err=%v, want exit 0", line, err)
		}
		if extra, err := readLineBounded(sr, 5*time.Second); !errors.Is(err, io.EOF) {
			t.Fatalf("expected io.EOF after child exit, got %q err=%v", extra, err)
		}

		// Now L1 must be immediately acquirable.
		if err := third.TryLock(); err != nil {
			t.Fatalf("third-party TryLock(L1) after child exit failed: %v", err)
		}
		_ = third.Unlock()
	})

	t.Run("child exits first while parent keeps L1", func(t *testing.T) {
		dir := t.TempDir()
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
			handoffHelperModeEnv+"=restore-parent",
			handoffHelperDirEnv+"="+dir,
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

		sr := bufio.NewReader(childStatusR)
		line, err := readLineBounded(sr, 5*time.Second)
		if err != nil || strings.TrimSpace(line) != "exit 0" {
			t.Fatalf("child exit = %q err=%v, want exit 0", line, err)
		}
		if extra, err := readLineBounded(sr, 5*time.Second); !errors.Is(err, io.EOF) {
			t.Fatalf("expected io.EOF, got %q err=%v", extra, err)
		}

		// Parent is still alive and must still hold L1 (child only closed fd).
		third := filelock.New(filepath.Join(dir, "l1.lock"))
		if err := third.TryLock(); !errors.Is(err, syscall.EWOULDBLOCK) {
			if err == nil {
				_ = third.Unlock()
			}
			t.Fatalf("third-party TryLock(L1) = %v, want EWOULDBLOCK while parent still running", err)
		}
		_ = parentIn.Close()
		_ = parent.Wait()
		if err := third.TryLock(); err != nil {
			t.Fatalf("third-party TryLock(L1) after parent exit failed: %v", err)
		}
		_ = third.Unlock()
	})

	t.Run("unrelated holder with unlocked fd rejected without writing", func(t *testing.T) {
		dir := t.TempDir()
		holder := exec.Command(os.Args[0], "-test.run=^$")
		holder.Env = append(os.Environ(),
			handoffHelperModeEnv+"=external-l1-holder",
			handoffHelperDirEnv+"="+dir,
		)
		hIn, _ := holder.StdinPipe()
		hOut, _ := holder.StdoutPipe()
		if err := holder.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = hIn.Close()
			_ = holder.Wait()
		})
		if line, err := readLineBounded(bufio.NewReader(hOut), 5*time.Second); err != nil || strings.TrimSpace(line) != "locked" {
			t.Fatalf("holder failed: %q err=%v", line, err)
		}

		childReleaseR, childReleaseW, _ := os.Pipe()
		childStatusR, childStatusW, _ := os.Pipe()
		t.Cleanup(func() {
			_ = childReleaseW.Close()
			_ = childStatusR.Close()
		})
		parent := exec.Command(os.Args[0], "-test.run=^$")
		parent.Env = append(os.Environ(),
			handoffHelperModeEnv+"=restore-parent",
			handoffHelperDirEnv+"="+dir,
			handoffHelperUnlockEnv+"=1",
		)
		pIn, _ := parent.StdinPipe()
		parent.ExtraFiles = []*os.File{childReleaseR, childStatusW}
		if err := parent.Start(); err != nil {
			t.Fatal(err)
		}
		_ = childReleaseR.Close()
		_ = childStatusW.Close()
		t.Cleanup(func() {
			_ = pIn.Close()
			_ = parent.Wait()
		})

		line, err := readLineBounded(bufio.NewReader(childStatusR), 5*time.Second)
		if err != nil || strings.TrimSpace(line) != "exit 1" {
			t.Fatalf("unlocked fd child = %q err=%v, want exit 1", line, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "restored.txt")); !os.IsNotExist(err) {
			t.Fatalf("restored.txt must not be written on rejected unlocked fd")
		}
	})
}

func TestCmdMerge_RealFlockSIGKILLAndParentKeep(t *testing.T) {
	setupNodes := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "nodes.conf"), []byte("Node1|1.2.3.4|443|pass123|obfs123|example.com\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "subroot"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("parent SIGKILL mid-write keeps L1 and L2 held until merge exits", func(t *testing.T) {
		dir := t.TempDir()
		setupNodes(t, dir)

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
			handoffHelperModeEnv+"=merge-parent",
			handoffHelperDirEnv+"="+dir,
			handoffHelperHoldEnv+"=1",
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

		sr := bufio.NewReader(childStatusR)
		line, err := readLineBounded(sr, 5*time.Second)
		if err != nil || strings.TrimSpace(line) != "writing" {
			_ = parent.Process.Kill()
			t.Fatalf("merge child did not reach write barrier: %q err=%v", line, err)
		}

		if err := parent.Process.Signal(syscall.SIGKILL); err != nil {
			t.Fatalf("SIGKILL parent: %v", err)
		}
		waitErr := parent.Wait()
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			t.Fatalf("parent.Wait() = %v, want SIGKILL", waitErr)
		}
		ws, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
			t.Fatalf("parent status = %v, want SIGKILL", waitErr)
		}

		thirdL1 := filelock.New(filepath.Join(dir, "l1.lock"))
		thirdL2 := filelock.New(filepath.Join(dir, "l2.lock"))
		if err := thirdL1.TryLock(); !errors.Is(err, syscall.EWOULDBLOCK) {
			if err == nil {
				_ = thirdL1.Unlock()
			}
			t.Fatalf("third-party TryLock(L1) = %v, want EWOULDBLOCK while merge child alive after parent SIGKILL", err)
		}
		if err := thirdL2.TryLock(); !errors.Is(err, syscall.EWOULDBLOCK) {
			if err == nil {
				_ = thirdL2.Unlock()
			}
			t.Fatalf("third-party TryLock(L2) = %v, want EWOULDBLOCK while merge child alive after parent SIGKILL", err)
		}

		_, _ = childReleaseW.Write([]byte("go\n"))
		_ = childReleaseW.Close()

		line, err = readLineBounded(sr, 5*time.Second)
		if err != nil || strings.TrimSpace(line) != "exit 0" {
			t.Fatalf("merge child exit = %q err=%v, want exit 0", line, err)
		}
		if extra, err := readLineBounded(sr, 5*time.Second); !errors.Is(err, io.EOF) {
			t.Fatalf("expected io.EOF, got %q err=%v", extra, err)
		}

		if err := thirdL1.TryLock(); err != nil {
			t.Fatalf("third-party TryLock(L1) after merge child exit failed: %v", err)
		}
		_ = thirdL1.Unlock()
		if err := thirdL2.TryLock(); err != nil {
			t.Fatalf("third-party TryLock(L2) after merge child exit failed: %v", err)
		}
		_ = thirdL2.Unlock()

		if _, err := os.Stat(filepath.Join(dir, "subroot", "tok1234567890abcd", "clash.yaml")); err != nil {
			t.Fatalf("expected clash.yaml to be written: %v", err)
		}
	})

	t.Run("merge child exits first while parent keeps L1 and L2", func(t *testing.T) {
		dir := t.TempDir()
		setupNodes(t, dir)

		childReleaseR, childReleaseW, _ := os.Pipe()
		childStatusR, childStatusW, _ := os.Pipe()
		t.Cleanup(func() {
			_ = childReleaseW.Close()
			_ = childStatusR.Close()
		})

		parent := exec.Command(os.Args[0], "-test.run=^$")
		parent.Env = append(os.Environ(),
			handoffHelperModeEnv+"=merge-parent",
			handoffHelperDirEnv+"="+dir,
		)
		parentIn, _ := parent.StdinPipe()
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

		sr := bufio.NewReader(childStatusR)
		line, err := readLineBounded(sr, 5*time.Second)
		if err != nil || strings.TrimSpace(line) != "exit 0" {
			t.Fatalf("merge child = %q err=%v, want exit 0", line, err)
		}
		if extra, err := readLineBounded(sr, 5*time.Second); !errors.Is(err, io.EOF) {
			t.Fatalf("expected io.EOF, got %q err=%v", extra, err)
		}

		thirdL1 := filelock.New(filepath.Join(dir, "l1.lock"))
		thirdL2 := filelock.New(filepath.Join(dir, "l2.lock"))
		if err := thirdL1.TryLock(); !errors.Is(err, syscall.EWOULDBLOCK) {
			if err == nil {
				_ = thirdL1.Unlock()
			}
			t.Fatalf("third-party TryLock(L1) = %v, want EWOULDBLOCK while parent still alive", err)
		}
		if err := thirdL2.TryLock(); !errors.Is(err, syscall.EWOULDBLOCK) {
			if err == nil {
				_ = thirdL2.Unlock()
			}
			t.Fatalf("third-party TryLock(L2) = %v, want EWOULDBLOCK while parent still alive", err)
		}
	})
}
