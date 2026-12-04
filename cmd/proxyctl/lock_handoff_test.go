package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/backup"
	"github.com/hlpclg/singbox-sub-manager/internal/hostlock"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/role"
)

func TestCmdRestore_HelpListsL1FDAndDryRunConflictsWithL1FD(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := cmdRestore([]string{"--help"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("restore --help exit = %d, want 0 (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "--l1-fd") {
		t.Fatalf("restore --help must advertise --l1-fd, got: %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = cmdRestore([]string{"/tmp/a.tar.gz", "--dry-run", "--l1-fd=9"}, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("restore --dry-run --l1-fd=9 exit = %d, want %d", code, exitUsage)
	}

	stdout.Reset()
	stderr.Reset()
	code = cmdRestore([]string{"/tmp/a.tar.gz", "--l1-fd=-1"}, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("restore --l1-fd=-1 exit = %d, want %d", code, exitUsage)
	}
}

func TestCmdRestore_DryRunNoLockAndInheritedL1Order(t *testing.T) {
	// --dry-run must never touch L1, L2, or L3.
	h := newHarness(t)
	h.install(t)
	if code, _, stderr := runCmd(t, "restore", "/tmp/archive.tar.gz", "--dry-run"); code != exitOK {
		t.Fatalf("dry-run exit = %d, stderr = %s", code, stderr)
	}
	if h.l1lock.tryCalls != 0 || h.lock.tryCalls != 0 || h.l3lock.tryCalls != 0 {
		t.Fatalf("dry-run took locks: L1=%d L2=%d L3=%d, want 0 0 0", h.l1lock.tryCalls, h.lock.tryCalls, h.l3lock.tryCalls)
	}

	// --l1-fd=9 adopts L1 without calling newL1Lock, then takes L2 -> L3 and
	// releases L3 -> L2 -> L1 (close-only).
	h2 := newHarness(t)
	var order []string
	newL1Called := false
	h2.env.newL1Lock = func() backup.Locker {
		newL1Called = true
		return &orderedLocker{name: "L1-new", order: &order}
	}
	h2.env.adoptL1 = func(fd int, path string) (backup.LockLease, error) {
		if fd != 9 {
			t.Fatalf("adoptL1 fd = %d, want 9", fd)
		}
		order = append(order, "adopt:L1")
		return &orderedLocker{name: "L1-inherited", order: &order}, nil
	}
	h2.env.newLock = func() backup.Locker { return &orderedLocker{name: "L2", order: &order} }
	h2.env.newL3Lock = func() backup.Locker { return &orderedLocker{name: "L3", order: &order} }
	h2.install(t)

	if code, _, stderr := runCmd(t, "restore", "/tmp/archive.tar.gz", "--l1-fd=9"); code != exitOK {
		t.Fatalf("restore --l1-fd=9 exit = %d, stderr = %s", code, stderr)
	}
	if newL1Called {
		t.Fatalf("newL1Lock must not be called when --l1-fd is supplied")
	}
	want := []string{"adopt:L1", "lock:L2", "lock:L3", "unlock:L3", "unlock:L2", "unlock:L1-inherited"}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
}

func makeRealityInstanceFixture(t *testing.T, state string, port int) (realitynode.Roots, realitynode.StateFS) {
	t.Helper()
	dir := t.TempDir()
	roots := realitynode.Roots{
		SystemdUnit:   filepath.Join(dir, "proxyctl-reality.service"),
		ConfigDir:     filepath.Join(dir, "etc"),
		Config:        filepath.Join(dir, "etc", "config.json"),
		StateDir:      filepath.Join(dir, "state"),
		Secrets:       filepath.Join(dir, "state", "secrets.json"),
		Instance:      filepath.Join(dir, "state", "instance.json"),
		Manifest:      filepath.Join(dir, "state", "manifest.json"),
		BinDir:        filepath.Join(dir, "bin"),
		TxnDir:        filepath.Join(dir, "txn"),
		TombstoneGlob: filepath.Join(dir, ".tomb-*"),
	}
	if err := os.MkdirAll(roots.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	secretsBytes, _ := json.Marshal(realitynode.SecretsFile{
		Schema:     1,
		UUID:       "11111111-1111-4111-8111-111111111111",
		PrivateKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		ShortID:    "01234567",
	})
	instBytes, _ := json.Marshal(realitynode.InstanceFile{
		Schema:        1,
		Name:          "R1",
		Server:        "1.2.3.4",
		ListenPort:    port,
		SNI:           "www.microsoft.com",
		SelfcheckPort: 18443,
	})
	if err := os.WriteFile(roots.Secrets, secretsBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roots.Instance, instBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	uid := os.Geteuid()
	gid := os.Getegid()
	entries := []realitynode.ManifestEntry{
		{Path: roots.StateDir, Mode: 0o700, UID: uid, GID: gid},
		{Path: roots.Secrets, Mode: 0o600, UID: uid, GID: gid, Schema: 1},
		{Path: roots.Instance, Mode: 0o600, UID: uid, GID: gid, Schema: 1},
	}
	if state == realitynode.ManifestStateInstalled {
		if err := os.MkdirAll(roots.ConfigDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(roots.BinDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cfgData := []byte(`{"inbounds":[]}`)
		unitData := []byte("[Unit]\nDescription=test\n")
		if err := os.WriteFile(roots.Config, cfgData, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(roots.SystemdUnit, unitData, 0o644); err != nil {
			t.Fatal(err)
		}
		cfgSum := sha256.Sum256(cfgData)
		unitSum := sha256.Sum256(unitData)
		entries = append(entries,
			realitynode.ManifestEntry{Path: roots.ConfigDir, Mode: 0o700, UID: uid, GID: gid},
			realitynode.ManifestEntry{Path: roots.BinDir, Mode: 0o755, UID: uid, GID: gid},
			realitynode.ManifestEntry{Path: roots.Config, Mode: 0o600, UID: uid, GID: gid, SHA256: hex.EncodeToString(cfgSum[:])},
			realitynode.ManifestEntry{Path: roots.SystemdUnit, Mode: 0o644, UID: uid, GID: gid, SHA256: hex.EncodeToString(unitSum[:])},
		)
	}
	manifest := realitynode.Manifest{
		Schema:         1,
		State:          state,
		SingboxCurrent: "1.14.1",
		Entries:        entries,
	}
	mBytes, _ := json.Marshal(manifest)
	if err := os.WriteFile(roots.Manifest, mBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return roots, realitynode.OSStateFS()
}

func TestCmdRestore_GuardMatrix(t *testing.T) {
	t.Run("installed 8443 allowed", func(t *testing.T) {
		h := newHarness(t)
		h.env.realityRoots, h.env.realityFS = makeRealityInstanceFixture(t, realitynode.ManifestStateInstalled, 8443)
		h.install(t)
		if code, _, stderr := runCmd(t, "restore", "/tmp/archive.tar.gz"); code != exitOK {
			t.Fatalf("exit = %d, want 0 (stderr=%s)", code, stderr)
		}
	})

	t.Run("keep-identity 8443 allowed", func(t *testing.T) {
		h := newHarness(t)
		h.env.realityRoots, h.env.realityFS = makeRealityInstanceFixture(t, realitynode.ManifestStateUninstalled, 8443)
		h.install(t)
		if code, _, stderr := runCmd(t, "restore", "/tmp/archive.tar.gz"); code != exitOK {
			t.Fatalf("exit = %d, want 0 (stderr=%s)", code, stderr)
		}
	})

	for _, port := range []int{80, 443} {
		t.Run("keep-identity port rejected even with --no-restart", func(t *testing.T) {
			h := newHarness(t)
			h.env.realityRoots, h.env.realityFS = makeRealityInstanceFixture(t, realitynode.ManifestStateUninstalled, port)
			h.install(t)
			if code, _, stderr := runCmd(t, "restore", "/tmp/archive.tar.gz", "--no-restart"); code != exitFailure {
				t.Fatalf("port %d exit = %d, want 1 (stderr=%s)", port, code, stderr)
			}
			if len(h.restoreOpts) != 0 {
				t.Fatalf("restore must not execute for port %d", port)
			}
		})
	}

	t.Run("unfinished reality txn rejected", func(t *testing.T) {
		h := newHarness(t)
		roots, fsys := makeRealityInstanceFixture(t, realitynode.ManifestStateUninstalled, 8443)
		if err := os.MkdirAll(roots.TxnDir, 0o700); err != nil {
			t.Fatal(err)
		}
		h.env.realityRoots, h.env.realityFS = roots, fsys
		h.install(t)
		if code, _, stderr := runCmd(t, "restore", "/tmp/archive.tar.gz"); code != exitFailure {
			t.Fatalf("exit = %d, want 1 (stderr=%s)", code, stderr)
		}
		if len(h.restoreOpts) != 0 {
			t.Fatalf("restore must not execute on unfinished reality txn")
		}
	})

	t.Run("publish tombstone without reality instance rejected", func(t *testing.T) {
		h := newHarness(t)
		dir := t.TempDir()
		tomb := filepath.Join(dir, ".publish.tomb-abc")
		if err := os.Mkdir(tomb, 0o700); err != nil {
			t.Fatal(err)
		}
		h.env.publishTombGlob = filepath.Join(dir, ".publish.tomb-*")
		h.install(t)
		code, _, stderr := runCmd(t, "restore", "/tmp/archive.tar.gz")
		if code != exitFailure {
			t.Fatalf("exit = %d, want 1 (stderr=%s)", code, stderr)
		}
		if !strings.Contains(stderr, "proxyctl node publish --recover") {
			t.Fatalf("stderr = %q, want publish --recover hint", stderr)
		}
		if len(h.restoreOpts) != 0 {
			t.Fatalf("restore must not execute when publish tombstone exists")
		}
	})
}

func TestCmdMerge_HelpAndFlagValidation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := cmdMerge([]string{"--help"}, &stdout, &stderr)
	if code != 2 && code != 0 {
		t.Fatalf("merge --help exit = %d, want 0 or 2", code)
	}
	combined := stdout.String() + stderr.String()
	if !strings.Contains(combined, "-l1-fd") || !strings.Contains(combined, "-l2-fd") {
		t.Fatalf("merge --help must advertise -l1-fd and -l2-fd, got: %q", combined)
	}

	for _, args := range [][]string{
		{"--l1-fd=9", "--nodes", "nodes.conf", "--output", t.TempDir()},
		{"--l2-fd=8", "--nodes", "nodes.conf", "--output", t.TempDir()},
		{"--l1-fd=-1", "--l2-fd=8", "--nodes", "nodes.conf", "--output", t.TempDir()},
	} {
		stdout.Reset()
		stderr.Reset()
		if got := cmdMerge(args, &stdout, &stderr); got != 2 {
			t.Fatalf("cmdMerge(%v) exit = %d, want 2 (stderr=%q)", args, got, stderr.String())
		}
	}
}

func TestCmdMerge_LockingAndPublishGuard(t *testing.T) {
	tmp := t.TempDir()
	nodesPath := filepath.Join(tmp, "nodes.conf")
	if err := os.WriteFile(nodesPath, []byte("Node1|1.2.3.4|443|pass123|obfs123|example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	liveRoot := filepath.Join(tmp, "subroot")
	if err := os.MkdirAll(liveRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	orig := newMergeLockEnv
	t.Cleanup(func() { newMergeLockEnv = orig })

	t.Run("non-live output directory takes no lock", func(t *testing.T) {
		acquireCalls := 0
		newMergeLockEnv = func() mergeLockEnv {
			return mergeLockEnv{
				subRoot: liveRoot,
				acquire: func(ctx context.Context, paths hostlock.Paths, opts hostlock.AcquireOptions, levels ...hostlock.Level) (*hostlock.Lease, error) {
					acquireCalls++
					t.Fatalf("acquire must not be called for non-live output")
					return nil, nil
				},
				publishTxnDir:   filepath.Join(tmp, "no-publish"),
				publishTombGlob: filepath.Join(tmp, "no-tomb-*"),
			}
		}
		outDir := filepath.Join(tmp, "offline-out")
		var so, se bytes.Buffer
		if code := cmdMerge([]string{"--nodes", nodesPath, "--output", outDir}, &so, &se); code != 0 {
			t.Fatalf("code=%d stderr=%s", code, se.String())
		}
		if acquireCalls != 0 {
			t.Fatalf("acquireCalls=%d, want 0", acquireCalls)
		}
	})

	t.Run("live output takes L1->L2 and releases reverse", func(t *testing.T) {
		var gotLevels []hostlock.Level
		var order []string
		newMergeLockEnv = func() mergeLockEnv {
			return mergeLockEnv{
				subRoot: liveRoot,
				lockPaths: hostlock.Paths{
					L1: filepath.Join(tmp, "l1.lock"),
					L2: filepath.Join(tmp, "l2.lock"),
				},
				acquire: func(ctx context.Context, paths hostlock.Paths, opts hostlock.AcquireOptions, levels ...hostlock.Level) (*hostlock.Lease, error) {
					gotLevels = append([]hostlock.Level(nil), levels...)
					return hostlock.Acquire(ctx, paths, hostlock.AcquireOptions{
						NewLocker: func(p string) backup.Locker {
							name := "L1"
							if p == paths.L2 {
								name = "L2"
							}
							return &orderedLocker{name: name, order: &order}
						},
					}, levels...)
				},
				publishTxnDir:   filepath.Join(tmp, "no-publish"),
				publishTombGlob: filepath.Join(tmp, "no-tomb-*"),
			}
		}
		outDir := filepath.Join(liveRoot, "tok1234567890abcd")
		var so, se bytes.Buffer
		if code := cmdMerge([]string{"--nodes", nodesPath, "--output", outDir}, &so, &se); code != 0 {
			t.Fatalf("code=%d stderr=%s", code, se.String())
		}
		if len(gotLevels) != 2 || gotLevels[0] != hostlock.L1 || gotLevels[1] != hostlock.L2 {
			t.Fatalf("levels = %v, want [L1 L2]", gotLevels)
		}
		wantOrder := []string{"lock:L1", "lock:L2", "unlock:L2", "unlock:L1"}
		if strings.Join(order, ",") != strings.Join(wantOrder, ",") {
			t.Fatalf("order = %v, want %v", order, wantOrder)
		}
	})

	t.Run("live output rejects leftover publish txn without writing", func(t *testing.T) {
		pubDir := filepath.Join(tmp, "publish-leftover")
		if err := os.MkdirAll(pubDir, 0o700); err != nil {
			t.Fatal(err)
		}
		newMergeLockEnv = func() mergeLockEnv {
			return mergeLockEnv{
				subRoot: liveRoot,
				lockPaths: hostlock.Paths{
					L1: filepath.Join(tmp, "l1.lock"),
					L2: filepath.Join(tmp, "l2.lock"),
				},
				acquire: func(ctx context.Context, paths hostlock.Paths, opts hostlock.AcquireOptions, levels ...hostlock.Level) (*hostlock.Lease, error) {
					return hostlock.Acquire(ctx, paths, hostlock.AcquireOptions{
						NewLocker: func(string) backup.Locker { return noopLocker{} },
					}, levels...)
				},
				publishTxnDir:   pubDir,
				publishTombGlob: filepath.Join(tmp, "no-tomb-*"),
			}
		}
		outDir := filepath.Join(liveRoot, "blocked-out")
		var so, se bytes.Buffer
		if code := cmdMerge([]string{"--nodes", nodesPath, "--output", outDir}, &so, &se); code != 1 {
			t.Fatalf("code=%d, want 1 (stderr=%s)", code, se.String())
		}
		if !strings.Contains(se.String(), "proxyctl node publish --recover") {
			t.Fatalf("stderr = %q, want publish --recover hint", se.String())
		}
		if _, err := os.Stat(filepath.Join(outDir, "clash.yaml")); !os.IsNotExist(err) {
			t.Fatalf("clash.yaml must not be written when publish txn exists")
		}
	})

	t.Run("offline output dir with clash.yaml symlink into live root is guarded and untouched", func(t *testing.T) {
		pubDir := filepath.Join(tmp, "publish-symlink-test")
		if err := os.MkdirAll(pubDir, 0o700); err != nil {
			t.Fatal(err)
		}
		liveTargetDir := filepath.Join(liveRoot, "live-tok")
		if err := os.MkdirAll(liveTargetDir, 0o755); err != nil {
			t.Fatal(err)
		}
		liveClash := filepath.Join(liveTargetDir, "clash.yaml")
		origContent := "original-live-clash"
		if err := os.WriteFile(liveClash, []byte(origContent), 0o644); err != nil {
			t.Fatal(err)
		}
		offlineDir := filepath.Join(tmp, "offline-symlink-dir")
		if err := os.MkdirAll(offlineDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(liveClash, filepath.Join(offlineDir, "clash.yaml")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}

		acquireCalled := false
		newMergeLockEnv = func() mergeLockEnv {
			return mergeLockEnv{
				subRoot: liveRoot,
				lockPaths: hostlock.Paths{
					L1: filepath.Join(tmp, "l1.lock"),
					L2: filepath.Join(tmp, "l2.lock"),
				},
				acquire: func(ctx context.Context, paths hostlock.Paths, opts hostlock.AcquireOptions, levels ...hostlock.Level) (*hostlock.Lease, error) {
					acquireCalled = true
					return hostlock.Acquire(ctx, paths, hostlock.AcquireOptions{
						NewLocker: func(string) backup.Locker { return noopLocker{} },
					}, levels...)
				},
				publishTxnDir:   pubDir,
				publishTombGlob: filepath.Join(tmp, "no-tomb-*"),
			}
		}

		var so, se bytes.Buffer
		if code := cmdMerge([]string{"--nodes", nodesPath, "--output", offlineDir}, &so, &se); code != 1 {
			t.Fatalf("code=%d, want 1 (stderr=%s)", code, se.String())
		}
		if !acquireCalled {
			t.Fatalf("expected L1->L2 lock to be acquired when clash.yaml symlink targets live root")
		}
		if !strings.Contains(se.String(), "proxyctl node publish --recover") {
			t.Fatalf("stderr=%q, want publish --recover hint", se.String())
		}
		got, err := os.ReadFile(liveClash)
		if err != nil || string(got) != origContent {
			t.Fatalf("live clash.yaml was modified: got=%q err=%v", string(got), err)
		}
	})

	t.Run("offline output dir with dangling clash.yaml symlink into live root is guarded and not created", func(t *testing.T) {
		pubDir := filepath.Join(tmp, "publish-dangling-target-test")
		if err := os.MkdirAll(pubDir, 0o700); err != nil {
			t.Fatal(err)
		}
		liveTargetDir := filepath.Join(liveRoot, "live-tok-new")
		if err := os.MkdirAll(liveTargetDir, 0o755); err != nil {
			t.Fatal(err)
		}
		nonExistentLiveClash := filepath.Join(liveTargetDir, "clash.yaml")
		offlineDir := filepath.Join(tmp, "offline-dangling-symlink-dir")
		if err := os.MkdirAll(offlineDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(nonExistentLiveClash, filepath.Join(offlineDir, "clash.yaml")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}

		acquireCalled := false
		newMergeLockEnv = func() mergeLockEnv {
			return mergeLockEnv{
				subRoot: liveRoot,
				lockPaths: hostlock.Paths{
					L1: filepath.Join(tmp, "l1.lock"),
					L2: filepath.Join(tmp, "l2.lock"),
				},
				acquire: func(ctx context.Context, paths hostlock.Paths, opts hostlock.AcquireOptions, levels ...hostlock.Level) (*hostlock.Lease, error) {
					acquireCalled = true
					return hostlock.Acquire(ctx, paths, hostlock.AcquireOptions{
						NewLocker: func(string) backup.Locker { return noopLocker{} },
					}, levels...)
				},
				publishTxnDir:   pubDir,
				publishTombGlob: filepath.Join(tmp, "no-tomb-*"),
			}
		}

		var so, se bytes.Buffer
		if code := cmdMerge([]string{"--nodes", nodesPath, "--output", offlineDir}, &so, &se); code != 1 {
			t.Fatalf("code=%d, want 1 (stderr=%s)", code, se.String())
		}
		if !acquireCalled {
			t.Fatalf("expected L1->L2 lock to be acquired for dangling clash.yaml symlink into live root")
		}
		if !strings.Contains(se.String(), "proxyctl node publish --recover") {
			t.Fatalf("stderr=%q, want publish --recover hint", se.String())
		}
		if _, err := os.Lstat(nonExistentLiveClash); !os.IsNotExist(err) {
			t.Fatalf("non-existent live clash.yaml must not be created via dangling symlink")
		}
	})

	t.Run("offline clash.yaml dangling symlink via dirlink/.. into live root is guarded and not created", func(t *testing.T) {
		pubDir := filepath.Join(tmp, "publish-dirlink-dotdot-test")
		if err := os.MkdirAll(pubDir, 0o700); err != nil {
			t.Fatal(err)
		}
		nestedLive := filepath.Join(liveRoot, "sub", "nested")
		siblingTok := filepath.Join(liveRoot, "sub", "tok")
		if err := os.MkdirAll(nestedLive, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(siblingTok, 0o755); err != nil {
			t.Fatal(err)
		}
		offlineDir := filepath.Join(tmp, "offline-dirlink-dotdot")
		if err := os.MkdirAll(offlineDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(nestedLive, filepath.Join(offlineDir, "dirlink")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		// dirlink/../tok/clash.yaml resolves via dirlink -> liveRoot/sub/nested
		// -> liveRoot/sub/tok/clash.yaml (which does not exist yet).
		// Use a raw literal (not filepath.Join, which lexically collapses "..").
		if err := os.Symlink("dirlink/../tok/clash.yaml", filepath.Join(offlineDir, "clash.yaml")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}

		acquireCalled := false
		newMergeLockEnv = func() mergeLockEnv {
			return mergeLockEnv{
				subRoot: liveRoot,
				lockPaths: hostlock.Paths{
					L1: filepath.Join(tmp, "l1.lock"),
					L2: filepath.Join(tmp, "l2.lock"),
				},
				acquire: func(ctx context.Context, paths hostlock.Paths, opts hostlock.AcquireOptions, levels ...hostlock.Level) (*hostlock.Lease, error) {
					acquireCalled = true
					return hostlock.Acquire(ctx, paths, hostlock.AcquireOptions{
						NewLocker: func(string) backup.Locker { return noopLocker{} },
					}, levels...)
				},
				publishTxnDir:   pubDir,
				publishTombGlob: filepath.Join(tmp, "no-tomb-*"),
			}
		}

		var so, se bytes.Buffer
		if code := cmdMerge([]string{"--nodes", nodesPath, "--output", offlineDir}, &so, &se); code != 1 {
			t.Fatalf("code=%d, want 1 (stderr=%s)", code, se.String())
		}
		if !acquireCalled {
			t.Fatalf("expected L1->L2 lock to be acquired for dirlink/.. dangling symlink into live root")
		}
		if !strings.Contains(se.String(), "proxyctl node publish --recover") {
			t.Fatalf("stderr=%q, want publish --recover hint", se.String())
		}
		if _, err := os.Lstat(filepath.Join(siblingTok, "clash.yaml")); !os.IsNotExist(err) {
			t.Fatalf("live clash.yaml must not be created via dirlink/.. dangling symlink")
		}
	})

	t.Run("dangling publish symlink rejects live merge without writing", func(t *testing.T) {
		danglingPub := filepath.Join(tmp, "publish-dangling-link")
		if err := os.Symlink(filepath.Join(tmp, "does-not-exist-target"), danglingPub); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		newMergeLockEnv = func() mergeLockEnv {
			return mergeLockEnv{
				subRoot: liveRoot,
				lockPaths: hostlock.Paths{
					L1: filepath.Join(tmp, "l1.lock"),
					L2: filepath.Join(tmp, "l2.lock"),
				},
				acquire: func(ctx context.Context, paths hostlock.Paths, opts hostlock.AcquireOptions, levels ...hostlock.Level) (*hostlock.Lease, error) {
					return hostlock.Acquire(ctx, paths, hostlock.AcquireOptions{
						NewLocker: func(string) backup.Locker { return noopLocker{} },
					}, levels...)
				},
				publishTxnDir:   danglingPub,
				publishTombGlob: filepath.Join(tmp, "no-tomb-*"),
			}
		}
		outDir := filepath.Join(liveRoot, "dangling-out")
		var so, se bytes.Buffer
		if code := cmdMerge([]string{"--nodes", nodesPath, "--output", outDir}, &so, &se); code != 1 {
			t.Fatalf("code=%d, want 1 (stderr=%s)", code, se.String())
		}
		if !strings.Contains(se.String(), "proxyctl node publish --recover") {
			t.Fatalf("stderr=%q, want publish --recover hint", se.String())
		}
		if _, err := os.Stat(filepath.Join(outDir, "clash.yaml")); !os.IsNotExist(err) {
			t.Fatalf("clash.yaml must not be written when dangling publish symlink exists")
		}
	})
}

func TestDefaultNodesLock_GuardMatrix(t *testing.T) {
	dir := t.TempDir()
	def := filepath.Join(dir, "nodes.conf")
	withOverriddenDefaultNodesPath(t, def)

	t.Run("cohost role StatusYes with Reality instance allowed", func(t *testing.T) {
		var acquireCalls int
		env := clearNodeLockEnv(t, alwaysAcquire(&acquireCalls))
		env.detectRole = func() role.Result { return role.Result{Status: role.StatusYes} }
		env.realityRoots, env.realityFS = makeRealityInstanceFixture(t, realitynode.ManifestStateInstalled, 8443)
		withOverriddenNodeLockEnv(t, env)

		fnCalled := false
		var stderr bytes.Buffer
		code := withDefaultNodesLock(def, &stderr, func() int {
			fnCalled = true
			return 0
		})
		if code != 0 || !fnCalled {
			t.Fatalf("cohost CRUD code=%d fnCalled=%v stderr=%s; want 0 true", code, fnCalled, stderr.String())
		}
	})

	t.Run("standalone role StatusNo with Reality instance rejected", func(t *testing.T) {
		var acquireCalls int
		env := clearNodeLockEnv(t, alwaysAcquire(&acquireCalls))
		env.detectRole = func() role.Result { return role.Result{Status: role.StatusNo} }
		env.realityRoots, env.realityFS = makeRealityInstanceFixture(t, realitynode.ManifestStateInstalled, 443)
		withOverriddenNodeLockEnv(t, env)

		fnCalled := false
		var stderr bytes.Buffer
		code := withDefaultNodesLock(def, &stderr, func() int {
			fnCalled = true
			return 0
		})
		if code != 1 || fnCalled {
			t.Fatalf("standalone node CRUD code=%d fnCalled=%v; want 1 false", code, fnCalled)
		}
	})

	t.Run("cohost role StatusYes still rejected on publish tombstone", func(t *testing.T) {
		var acquireCalls int
		env := clearNodeLockEnv(t, alwaysAcquire(&acquireCalls))
		env.detectRole = func() role.Result { return role.Result{Status: role.StatusYes} }
		tomb := filepath.Join(dir, ".publish.tomb-1")
		if err := os.Mkdir(tomb, 0o700); err != nil {
			t.Fatal(err)
		}
		env.publishTombGlob = filepath.Join(dir, ".publish.tomb-*")
		withOverriddenNodeLockEnv(t, env)

		fnCalled := false
		var stderr bytes.Buffer
		code := withDefaultNodesLock(def, &stderr, func() int {
			fnCalled = true
			return 0
		})
		if code != 1 || fnCalled {
			t.Fatalf("publish tombstone code=%d fnCalled=%v; want 1 false", code, fnCalled)
		}
		if !strings.Contains(stderr.String(), "proxyctl node publish --recover") {
			t.Fatalf("stderr = %q, want publish --recover hint", stderr.String())
		}
	})

	_ = time.Second
}
