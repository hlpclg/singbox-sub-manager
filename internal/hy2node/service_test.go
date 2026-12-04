package hy2node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
)

type fakeSystemd struct {
	loaded  bool
	enabled string
	active  string
	pid     int
	calls   []string
}

func (f *fakeSystemd) LoadState(context.Context, string) (bool, error)       { return f.loaded, nil }
func (f *fakeSystemd) UnitFileState(context.Context, string) (string, error) { return f.enabled, nil }
func (f *fakeSystemd) SetUnitFileState(_ context.Context, _, want string) error {
	f.calls = append(f.calls, "set-unit-file-state:"+want)
	f.enabled = want
	return nil
}
func (f *fakeSystemd) DaemonReload(context.Context) error {
	f.calls = append(f.calls, "daemon-reload")
	return nil
}
func (f *fakeSystemd) Start(context.Context, string) error {
	f.calls = append(f.calls, "start")
	f.loaded = true
	f.active = "active"
	return nil
}
func (f *fakeSystemd) Stop(context.Context, string) error {
	f.calls = append(f.calls, "stop")
	f.active = "inactive"
	return nil
}
func (f *fakeSystemd) Restart(context.Context, string) error {
	f.calls = append(f.calls, "restart")
	f.loaded = true
	f.active = "active"
	return nil
}
func (f *fakeSystemd) ActiveState(context.Context, string) (string, error) { return f.active, nil }
func (f *fakeSystemd) MainPID(context.Context, string) (int, error)        { return f.pid, nil }

func newTestEnv(t *testing.T) (*Env, *fakeSystemd) {
	t.Helper()
	r := testRoots(t)
	sd := &fakeSystemd{active: "active", pid: 4242}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	env := &Env{
		Roots:               r,
		FS:                  OSStateFS(),
		TrustedOwnerUID:     os.Getuid(),
		TrustedOwnerGID:     os.Getgid(),
		Now:                 func() time.Time { return now },
		GOARCH:              "amd64",
		LegacySingboxConfig: filepath.Join(filepath.Dir(r.ConfigDir), "legacy-singbox.json"),
		LegacySingboxUnit:   filepath.Join(filepath.Dir(r.SystemdUnit), "legacy-sing-box.service"),
		DownloadSingbox: func(_ context.Context, ver, arch, sha string) ([]byte, error) {
			return []byte("#!/bin/sh\necho sing-box-" + ver + "\n"), nil
		},
		Systemd: sd,
		UDPGate: func(activeState string, mainPID int, listenPort int, expectedBin string) error {
			return nil
		},
		Selfcheck: func(context.Context, SelfcheckParams) error {
			return nil
		},
		PickSelfcheckPort: func(int) (int, error) { return 54321, nil },
		RollbackBudget:    5 * time.Second,
		UDPReadyTimeout:   50 * time.Millisecond,
		UDPReadyInterval:  10 * time.Millisecond,
	}
	return env, sd
}

func TestHy2Service_FullLifecycle(t *testing.T) {
	env, _ := newTestEnv(t)
	ctx := context.Background()

	// 1. Install
	res := Install(ctx, env, InstallPlan{
		Params: InstallParams{Name: "hy2-node1", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
	})
	if res.ExitCode != ExitOK {
		t.Fatalf("Install exit = %d, stderr = %s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "--min-version v0.11.0 --type hysteria2") {
		t.Fatalf("Install stdout missing expected command: %q", res.Stdout)
	}
	if got := DetectInstanceState(env.FS, env.Roots).Status; got != StatusInstalled {
		t.Fatalf("after Install: status = %v, want Installed", got)
	}

	origSecrets, err := os.ReadFile(env.Roots.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	origCert, err := os.ReadFile(env.Roots.Cert)
	if err != nil {
		t.Fatal(err)
	}

	// 2. Show (Installed)
	showRes := Show(ctx, env)
	if showRes.ExitCode != ExitOK || !strings.Contains(showRes.Stdout, "--type hysteria2") {
		t.Fatalf("Show exit = %d stdout=%q stderr=%q", showRes.ExitCode, showRes.Stdout, showRes.Stderr)
	}

	// 3. Reinstall when cert is expiring (<30d left) -> renews cert, keeps secrets
	later := time.Date(2027, 11, 15, 12, 0, 0, 0, time.UTC)
	env.Now = func() time.Time { return later }
	reRes := Reinstall(ctx, env, ReinstallPlan{})
	if reRes.ExitCode != ExitOK {
		t.Fatalf("Reinstall exit = %d stderr=%s", reRes.ExitCode, reRes.Stderr)
	}
	newCert, err := os.ReadFile(env.Roots.Cert)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(origCert, newCert) {
		t.Fatal("expected Reinstall to renew certificate expiring within 30 days")
	}
	afterSecrets, _ := os.ReadFile(env.Roots.Secrets)
	if !bytes.Equal(origSecrets, afterSecrets) {
		t.Fatal("Reinstall must preserve secrets.json")
	}

	// 4. Uninstall (keep-identity)
	unRes := Uninstall(ctx, env, UninstallPlan{Purge: false})
	if unRes.ExitCode != ExitOK || !strings.Contains(unRes.Stdout, "node disable --publish") {
		t.Fatalf("Uninstall keep-identity exit=%d stdout=%q stderr=%q", unRes.ExitCode, unRes.Stdout, unRes.Stderr)
	}
	if got := DetectInstanceState(env.FS, env.Roots).Status; got != StatusUninstalledKeepIdentity {
		t.Fatalf("after keep-identity uninstall: status = %v, want UninstalledKeepIdentity", got)
	}
	if _, err := os.Stat(env.Roots.Cert); !os.IsNotExist(err) {
		t.Fatal("keep-identity uninstall must remove cert")
	}

	// 5. Reinstall from keep-identity -> reuses original password & regenerates cert
	re2 := Reinstall(ctx, env, ReinstallPlan{})
	if re2.ExitCode != ExitOK || !strings.Contains(re2.Stdout, "node enable --publish") {
		t.Fatalf("Reinstall from keep-identity exit=%d stdout=%q stderr=%q", re2.ExitCode, re2.Stdout, re2.Stderr)
	}
	if got := DetectInstanceState(env.FS, env.Roots).Status; got != StatusInstalled {
		t.Fatalf("after reinstall from keep-identity: status = %v, want Installed", got)
	}
	var sec SecretsFile
	secRaw, _ := os.ReadFile(env.Roots.Secrets)
	_ = json.Unmarshal(secRaw, &sec)
	if !bytes.Equal(origSecrets, secRaw) || sec.Password == "" {
		t.Fatal("reinstall from keep-identity must reuse original secrets")
	}

	// 6. Uninstall --purge --export-backup
	backupPath := filepath.Join(t.TempDir(), "hy2-id-backup.tar.gz")
	purgeRes := Uninstall(ctx, env, UninstallPlan{Purge: true, ExportBackup: backupPath})
	if purgeRes.ExitCode != ExitOK || !strings.Contains(purgeRes.Stdout, "node remove --publish") {
		t.Fatalf("Uninstall purge exit=%d stdout=%q stderr=%q", purgeRes.ExitCode, purgeRes.Stdout, purgeRes.Stderr)
	}
	if got := DetectInstanceState(env.FS, env.Roots).Status; got != StatusNotInstalled {
		t.Fatalf("after purge: status = %v, want NotInstalled", got)
	}
	if st, err := os.Stat(backupPath); err != nil || st.Size() == 0 {
		t.Fatalf("expected non-empty exported identity backup at %s: %v", backupPath, err)
	}
}

func TestHy2Service_ReinstallFailureRollsBackCertAndKeyPair(t *testing.T) {
	env, _ := newTestEnv(t)
	ctx := context.Background()

	res := Install(ctx, env, InstallPlan{
		Params: InstallParams{Name: "hy2-rb", Server: "1.2.3.4", Port: 443, SNI: "www.bing.com"},
	})
	if res.ExitCode != ExitOK {
		t.Fatalf("Install failed: %s", res.Stderr)
	}
	origCert, _ := os.ReadFile(env.Roots.Cert)
	origKey, _ := os.ReadFile(env.Roots.Key)

	// Trigger cert renewal AND fail selfcheck -> must roll back BOTH cert and key to originals.
	env.Now = func() time.Time { return time.Date(2027, 11, 20, 0, 0, 0, 0, time.UTC) }
	env.Selfcheck = func(context.Context, SelfcheckParams) error {
		return errors.New("simulated selfcheck failure")
	}
	reRes := Reinstall(ctx, env, ReinstallPlan{})
	if reRes.ExitCode != ExitRolledBack {
		t.Fatalf("Reinstall failure exit = %d, want %d (stderr=%s)", reRes.ExitCode, ExitRolledBack, reRes.Stderr)
	}
	gotCert, _ := os.ReadFile(env.Roots.Cert)
	gotKey, _ := os.ReadFile(env.Roots.Key)
	if !bytes.Equal(origCert, gotCert) || !bytes.Equal(origKey, gotKey) {
		t.Fatal("failed Reinstall must atomically restore original server.crt and server.key pair")
	}
	if st := DetectInstanceState(env.FS, env.Roots).Status; st != StatusInstalled {
		t.Fatalf("after rollback: status = %v, want Installed", st)
	}
}

func TestHy2Service_InstallFailureRollsBackAndRejectsLegacySingbox(t *testing.T) {
	// 1. Legacy sing-box present -> Install rejected with exit 1, zero writes
	env1, _ := newTestEnv(t)
	if err := os.MkdirAll(filepath.Dir(env1.LegacySingboxConfig), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env1.LegacySingboxConfig, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	res := Install(context.Background(), env1, InstallPlan{
		Params: InstallParams{Name: "hy2-leg", Server: "1.2.3.4", Port: 443, SNI: "www.bing.com"},
	})
	if res.ExitCode != ExitError {
		t.Fatalf("legacy sing-box Install exit = %d, want 1", res.ExitCode)
	}
	if st := DetectInstanceState(env1.FS, env1.Roots).Status; st != StatusNotInstalled {
		t.Fatalf("expected NotInstalled after legacy refusal, got %v", st)
	}

	// 2. UDP gate failure during Install -> rolls back cleanly to NotInstalled (exit 4)
	env2, _ := newTestEnv(t)
	env2.UDPGate = func(string, int, int, string) error { return errors.New("udp port owned by another pid") }
	res2 := Install(context.Background(), env2, InstallPlan{
		Params: InstallParams{Name: "hy2-fail", Server: "1.2.3.4", Port: 443, SNI: "www.bing.com"},
	})
	if res2.ExitCode != ExitRolledBack {
		t.Fatalf("failed Install exit = %d, want %d (stderr=%s)", res2.ExitCode, ExitRolledBack, res2.Stderr)
	}
	if st := DetectInstanceState(env2.FS, env2.Roots).Status; st != StatusNotInstalled {
		t.Fatalf("after rolled-back Install: status = %v, want NotInstalled", st)
	}

	// 3. Leftover tombstone -> StatusUnfinishedTxn -> Recover cleans it
	tomb := filepath.Join(filepath.Dir(env2.Roots.TxnDir), ".proxyctl-hy2-txn.tomb-deadbeef")
	if err := os.MkdirAll(tomb, 0700); err != nil {
		t.Fatal(err)
	}
	if st := DetectInstanceState(env2.FS, env2.Roots).Status; st != StatusUnfinishedTxn {
		t.Fatalf("expected UnfinishedTxn with tombstone, got %v", st)
	}
	recRes := Recover(context.Background(), env2, RecoverPlan{})
	if recRes.ExitCode != ExitOK {
		t.Fatalf("Recover exit = %d stderr=%s", recRes.ExitCode, recRes.Stderr)
	}
	if st := DetectInstanceState(env2.FS, env2.Roots).Status; st != StatusNotInstalled {
		t.Fatalf("after Recover: status = %v, want NotInstalled", st)
	}
}

func TestHy2Service_SolReviewRegressions(t *testing.T) {
	ctx := context.Background()

	t.Run("P1-1: selfcheck failure rolls back systemd to inactive and disabled", func(t *testing.T) {
		env, sd := newTestEnv(t)
		sd.active = "inactive"
		sd.enabled = ""
		env.Selfcheck = func(context.Context, SelfcheckParams) error {
			return errors.New("injected selfcheck failure")
		}
		res := Install(ctx, env, InstallPlan{
			Params: InstallParams{Name: "hy2-rb", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		})
		if res.ExitCode != ExitRolledBack {
			t.Fatalf("Install exit = %d, want %d (stderr=%s)", res.ExitCode, ExitRolledBack, res.Stderr)
		}
		if sd.active != "inactive" || sd.enabled != "disabled" {
			t.Fatalf("systemd not rolled back: active=%q enabled=%q calls=%v", sd.active, sd.enabled, sd.calls)
		}
		if st := DetectInstanceState(env.FS, env.Roots).Status; st != StatusNotInstalled {
			t.Fatalf("after rollback status = %v, want NotInstalled", st)
		}
	})

	t.Run("P1-2: cross-version Reinstall followed by Uninstall removes all versions, and Recover returns 1 when clean / 5 on corrupt txn", func(t *testing.T) {
		env, _ := newTestEnv(t)
		env.PinnedVersion = "1.14.1"
		res := Install(ctx, env, InstallPlan{
			Params: InstallParams{Name: "hy2-xv", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		})
		if res.ExitCode != ExitOK {
			t.Fatalf("Install exit=%d stderr=%s", res.ExitCode, res.Stderr)
		}
		// Cross-version reinstall to 1.14.2 (retains 1.14.1 on disk as singbox_previous).
		reRes := Reinstall(ctx, env, ReinstallPlan{
			SingboxVersion: "1.14.2",
			SingboxSHA256:  strings.Repeat("a", 64),
		})
		if reRes.ExitCode != ExitOK {
			t.Fatalf("Reinstall exit=%d stderr=%s", reRes.ExitCode, reRes.Stderr)
		}
		// Uninstall must remove both 1.14.1 and 1.14.2 and succeed cleanly.
		unRes := Uninstall(ctx, env, UninstallPlan{Purge: true})
		if unRes.ExitCode != ExitOK {
			t.Fatalf("Uninstall after cross-version Reinstall failed: exit=%d stderr=%s", unRes.ExitCode, unRes.Stderr)
		}
		if st := DetectInstanceState(env.FS, env.Roots).Status; st != StatusNotInstalled {
			t.Fatalf("after purge status = %v, want NotInstalled", st)
		}
		// Recover when no unfinished txn must return ExitError (1).
		if r := Recover(ctx, env, RecoverPlan{}); r.ExitCode != ExitError {
			t.Fatalf("Recover with no txn exit = %d, want %d", r.ExitCode, ExitError)
		}
		// Corrupt txn dir (non-empty without journal.json) -> Recover must return ExitRollbackFailed (5).
		if err := os.MkdirAll(env.Roots.TxnDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(env.Roots.TxnDir, "stray"), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		if r := Recover(ctx, env, RecoverPlan{}); r.ExitCode != ExitRollbackFailed {
			t.Fatalf("Recover on corrupt txn exit = %d, want %d (stderr=%s)", r.ExitCode, ExitRollbackFailed, r.Stderr)
		}
	})

	t.Run("P1-3: Reinstall renews missing server.crt in-transaction", func(t *testing.T) {
		env, _ := newTestEnv(t)
		res := Install(ctx, env, InstallPlan{
			Params: InstallParams{Name: "hy2-cert", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		})
		if res.ExitCode != ExitOK {
			t.Fatalf("Install exit=%d stderr=%s", res.ExitCode, res.Stderr)
		}
		oldKey, err := os.ReadFile(env.Roots.Key)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(env.Roots.Cert); err != nil {
			t.Fatal(err)
		}
		if st := DetectInstanceState(env.FS, env.Roots).Status; st != StatusInconsistent {
			t.Fatalf("missing cert should be Inconsistent for read-only detect, got %v", st)
		}
		reRes := Reinstall(ctx, env, ReinstallPlan{})
		if reRes.ExitCode != ExitOK {
			t.Fatalf("Reinstall with missing cert failed: exit=%d stderr=%s", reRes.ExitCode, reRes.Stderr)
		}
		if st := DetectInstanceState(env.FS, env.Roots).Status; st != StatusInstalled {
			t.Fatalf("after cert renewal status = %v, want Installed", st)
		}
		newCert, err := os.ReadFile(env.Roots.Cert)
		if err != nil {
			t.Fatal(err)
		}
		newKey, err := os.ReadFile(env.Roots.Key)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(oldKey, newKey) {
			t.Fatal("expected paired cert+key renewal to rotate server.key as well")
		}
		if renew, reason := CertNeedsRenewal(newCert, newKey, "www.bing.com", env.Now()); renew {
			t.Fatalf("renewed cert still needs renewal: %s", reason)
		}
	})

	t.Run("P1-4: UDP startup gate retries until bound and rejects unreadable /proc/net/udp*", func(t *testing.T) {
		env, _ := newTestEnv(t)
		env.UDPReadyTimeout = 500 * time.Millisecond
		env.UDPReadyInterval = 10 * time.Millisecond
		attempts := 0
		env.UDPGate = func(string, int, int, string) error {
			attempts++
			if attempts < 3 {
				return errors.New("no UDP socket bound on port 8443")
			}
			return nil
		}
		res := Install(ctx, env, InstallPlan{
			Params: InstallParams{Name: "hy2-retry", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		})
		if res.ExitCode != ExitOK || attempts != 3 {
			t.Fatalf("Install exit=%d attempts=%d, want 0 and 3 (stderr=%s)", res.ExitCode, attempts, res.Stderr)
		}

		// VerifyUDPGate must reject /proc/net/udp read error and /proc/net/udp6 non-ENOENT error.
		err4 := VerifyUDPGate("active", 100, 8443, "/bin/sing-box", UDPGateDeps{
			ReadUDP4: func() ([]byte, error) { return nil, errors.New("permission denied") },
			ReadUDP6: func() ([]byte, error) {
				return []byte("sl local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode\n"), nil
			},
		})
		if err4 == nil {
			t.Fatal("VerifyUDPGate must fail when /proc/net/udp returns error")
		}
		err6 := VerifyUDPGate("active", 100, 8443, "/bin/sing-box", UDPGateDeps{
			ReadUDP4: func() ([]byte, error) {
				return []byte("  sl  local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n   0: 00000000:20FB 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 12345\n"), nil
			},
			ReadUDP6:     func() ([]byte, error) { return nil, errors.New("EACCES") },
			OwnerByInode: func(map[string]bool) (map[string][]int, error) { return map[string][]int{"12345": {100}}, nil },
			ReadExe:      func(int) (string, error) { return "/bin/sing-box", nil },
		})
		if err6 == nil {
			t.Fatal("VerifyUDPGate must fail when /proc/net/udp6 returns non-ENOENT error")
		}
	})

	t.Run("P1-5: DetectInstanceState rejects manifest.json mode 0644 and symlinked manifest.json", func(t *testing.T) {
		env, _ := newTestEnv(t)
		res := Install(ctx, env, InstallPlan{
			Params: InstallParams{Name: "hy2-man", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		})
		if res.ExitCode != ExitOK {
			t.Fatalf("Install exit=%d stderr=%s", res.ExitCode, res.Stderr)
		}
		if err := os.Chmod(env.Roots.Manifest, 0644); err != nil {
			t.Fatal(err)
		}
		if st := DetectInstanceState(env.FS, env.Roots).Status; st != StatusInconsistent {
			t.Fatalf("manifest 0644 should be Inconsistent, got %v", st)
		}
		_ = os.Chmod(env.Roots.Manifest, 0600)
		// Replace manifest.json with a symlink pointing to an identical 0600 file.
		data, err := os.ReadFile(env.Roots.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(t.TempDir(), "outside-manifest.json")
		if err := os.WriteFile(outside, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(env.Roots.Manifest); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, env.Roots.Manifest); err != nil {
			t.Fatal(err)
		}
		if st := DetectInstanceState(env.FS, env.Roots).Status; st != StatusInconsistent {
			t.Fatalf("symlinked manifest should be Inconsistent, got %v", st)
		}
	})

	t.Run("P1-6: CheckNoLegacySingbox rejects /usr/lib/systemd/system/sing-box.service", func(t *testing.T) {
		fakeStat := func(p string) (os.FileInfo, error) {
			if p == LegacySingboxUsrUnitPath {
				return os.Stat(".")
			}
			return nil, os.ErrNotExist
		}
		if err := CheckNoLegacySingbox(fakeStat, "", ""); err == nil {
			t.Fatal("CheckNoLegacySingbox must reject /usr/lib/systemd/system/sing-box.service")
		}
	})

	t.Run("R2 P1-1: enable failure with disabled unit rolls back cleanly; inactive/disabled Reinstall rolls back to inactive/disabled", func(t *testing.T) {
		// 1a: DaemonReload transitions unit to "disabled", SetUnitFileState("enabled") fails -> must roll back with ExitRolledBack (4).
		env1, _ := newTestEnv(t)
		sd1 := &customSystemd{
			onDaemonReload: func(s *customSystemd) error {
				s.loaded = true
				if s.enabled == "" {
					s.enabled = "disabled"
				}
				return nil
			},
			onSetUnitFileState: func(s *customSystemd, want string) error {
				if want == "enabled" {
					return errors.New("injected enable failure")
				}
				s.enabled = want
				return nil
			},
		}
		env1.Systemd = sd1
		res1 := Install(ctx, env1, InstallPlan{
			Params: InstallParams{Name: "hy2-enfail", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		})
		if res1.ExitCode != ExitRolledBack {
			t.Fatalf("Install enable-fail exit = %d, want %d (stderr=%s)", res1.ExitCode, ExitRolledBack, res1.Stderr)
		}
		if st := DetectInstanceState(env1.FS, env1.Roots).Status; st != StatusNotInstalled {
			t.Fatalf("after enable-fail rollback status = %v, want NotInstalled", st)
		}

		// 1b: Reinstall on an inactive/disabled installed instance that fails selfcheck must restore inactive/disabled.
		env2, sd2 := newTestEnv(t)
		if r := Install(ctx, env2, InstallPlan{
			Params: InstallParams{Name: "hy2-inact", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		}); r.ExitCode != ExitOK {
			t.Fatalf("Install exit=%d stderr=%s", r.ExitCode, r.Stderr)
		}
		sd2.active = "inactive"
		sd2.enabled = "disabled"
		env2.Selfcheck = func(context.Context, SelfcheckParams) error { return errors.New("selfcheck fail") }
		reRes := Reinstall(ctx, env2, ReinstallPlan{})
		if reRes.ExitCode != ExitRolledBack {
			t.Fatalf("Reinstall exit=%d, want %d (stderr=%s)", reRes.ExitCode, ExitRolledBack, reRes.Stderr)
		}
		if sd2.active != "inactive" || sd2.enabled != "disabled" {
			t.Fatalf("reinstall rollback changed systemd state: active=%q enabled=%q, want inactive/disabled", sd2.active, sd2.enabled)
		}
	})

	t.Run("R2 P1-2: dangling symlink TxnDir fails Recover with 5; extra file in BinDir blocks Uninstall with 1 before touching files", func(t *testing.T) {
		env, _ := newTestEnv(t)
		if err := os.MkdirAll(filepath.Dir(env.Roots.TxnDir), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(t.TempDir(), "nonexistent"), env.Roots.TxnDir); err != nil {
			t.Fatal(err)
		}
		if r := Recover(ctx, env, RecoverPlan{}); r.ExitCode != ExitRollbackFailed {
			t.Fatalf("Recover on dangling TxnDir symlink exit=%d, want %d (stderr=%s)", r.ExitCode, ExitRollbackFailed, r.Stderr)
		}

		env2, _ := newTestEnv(t)
		if r := Install(ctx, env2, InstallPlan{
			Params: InstallParams{Name: "hy2-extra", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		}); r.ExitCode != ExitOK {
			t.Fatalf("Install exit=%d stderr=%s", r.ExitCode, r.Stderr)
		}
		if err := os.WriteFile(filepath.Join(env2.Roots.BinDir, "stray.txt"), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
		unRes := Uninstall(ctx, env2, UninstallPlan{Purge: true})
		if unRes.ExitCode != ExitError {
			t.Fatalf("Uninstall with extra file in BinDir exit=%d, want %d (stderr=%s)", unRes.ExitCode, ExitError, unRes.Stderr)
		}
		if st := DetectInstanceState(env2.FS, env2.Roots).Status; st != StatusInstalled {
			t.Fatalf("refused Uninstall must leave instance Installed, got %v", st)
		}
	})

	t.Run("R2 P1-4: waitUDPGate enforces UDPReadyTimeout on slow systemd query and rejects cancelled ctx", func(t *testing.T) {
		env, _ := newTestEnv(t)
		env.UDPReadyTimeout = 20 * time.Millisecond
		env.UDPReadyInterval = 5 * time.Millisecond
		env.Systemd = &customSystemd{
			onActiveState: func(c context.Context) (string, error) {
				<-c.Done()
				return "", c.Err()
			},
		}
		outerCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := waitUDPGate(outerCtx, env, 8443, "/bin/sing-box")
		elapsed := time.Since(start)
		if err == nil || elapsed > 200*time.Millisecond {
			t.Fatalf("waitUDPGate slow query: err=%v elapsed=%v, want quick timeout error", err, elapsed)
		}

		cancelledCtx, c2 := context.WithCancel(context.Background())
		c2()
		env2, _ := newTestEnv(t)
		if err := waitUDPGate(cancelledCtx, env2, 8443, "/bin/sing-box"); err == nil {
			t.Fatal("waitUDPGate must fail when ctx is already cancelled even if probe would pass")
		}
	})

	t.Run("R2 P1-5: DetectInstanceState rejects dangling unit symlink in keep-identity, setuid manifest, and symlinked versions/", func(t *testing.T) {
		// 5a: setuid bit on manifest.json
		env, _ := newTestEnv(t)
		if r := Install(ctx, env, InstallPlan{
			Params: InstallParams{Name: "hy2-suid", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		}); r.ExitCode != ExitOK {
			t.Fatalf("Install exit=%d stderr=%s", r.ExitCode, r.Stderr)
		}
		if err := os.Chmod(env.Roots.Manifest, 0600|os.ModeSetuid); err != nil {
			t.Fatal(err)
		}
		if st := DetectInstanceState(env.FS, env.Roots).Status; st != StatusInconsistent {
			t.Fatalf("setuid manifest.json should be Inconsistent, got %v", st)
		}
		_ = os.Chmod(env.Roots.Manifest, 0600)

		// 5b: symlinked versions/ directory
		verDir := filepath.Join(env.Roots.BinDir, "versions")
		movedVer := filepath.Join(t.TempDir(), "moved-versions")
		if err := os.Rename(verDir, movedVer); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(movedVer, verDir); err != nil {
			t.Fatal(err)
		}
		if st := DetectInstanceState(env.FS, env.Roots).Status; st != StatusInconsistent {
			t.Fatalf("symlinked versions/ dir should be Inconsistent, got %v", st)
		}
		_ = os.Remove(verDir)
		_ = os.Rename(movedVer, verDir)

		// 5c: keep-identity with dangling unit symlink
		if r := Uninstall(ctx, env, UninstallPlan{Purge: false}); r.ExitCode != ExitOK {
			t.Fatalf("Uninstall keep-identity exit=%d stderr=%s", r.ExitCode, r.Stderr)
		}
		if err := os.Symlink(filepath.Join(t.TempDir(), "no-such-unit"), env.Roots.SystemdUnit); err != nil {
			t.Fatal(err)
		}
		if st := DetectInstanceState(env.FS, env.Roots).Status; st != StatusInconsistent {
			t.Fatalf("dangling unit symlink in keep-identity should be Inconsistent, got %v", st)
		}
	})

	t.Run("R2 P1-10: Recover --abandon returns ExitError (1) when preconditions not met", func(t *testing.T) {
		env, _ := newTestEnv(t)
		env.fillDefaults()
		tx, err := beginHy2Txn(env, "install", transaction.UnitState{LoadState: "not-found", ActiveState: "inactive"}, "", "1.14.1")
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.ensureDir(ctx, "configRoot/"+filepath.Base(env.Roots.ConfigDir), 0700); err != nil {
			t.Fatal(err)
		}
		// Leave transaction unfinished with a modified directory on disk (cannot abandon).
		tx.close()
		r := Recover(ctx, env, RecoverPlan{Abandon: true})
		if r.ExitCode != ExitError {
			t.Fatalf("Recover --abandon ineligible exit=%d, want %d (stderr=%s)", r.ExitCode, ExitError, r.Stderr)
		}
	})

	t.Run("R3 P1-1/2/4: systemd query failure, uninstall pre-flight zero-write, and UDP gate deadline-after-success", func(t *testing.T) {
		// 1a: Reinstall fails with exit 1 before writing if ActiveState query fails.
		env1, _ := newTestEnv(t)
		if r := Install(ctx, env1, InstallPlan{
			Params: InstallParams{Name: "hy2-r3-1", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		}); r.ExitCode != ExitOK {
			t.Fatalf("Install exit=%d stderr=%s", r.ExitCode, r.Stderr)
		}
		env1.Systemd = &customSystemd{
			loaded:  true,
			enabled: "enabled",
			active:  "active",
			onActiveState: func(context.Context) (string, error) {
				return "", errors.New("systemd dbus unavailable")
			},
		}
		if r := Reinstall(ctx, env1, ReinstallPlan{}); r.ExitCode != ExitError {
			t.Fatalf("Reinstall with ActiveState error exit=%d, want %d (stderr=%s)", r.ExitCode, ExitError, r.Stderr)
		}

		// 1b: Install rolls back cleanly when UnitFileState query fails right after DaemonReload.
		env2, _ := newTestEnv(t)
		reloaded := false
		env2.Systemd = &customSystemd{
			onDaemonReload: func(s *customSystemd) error {
				reloaded = true
				s.loaded = true
				s.enabled = "disabled"
				return nil
			},
			onUnitFileState: func(s *customSystemd) (string, error) {
				if reloaded {
					// Fail once right after DaemonReload, then allow recovery to read live state.
					reloaded = false
					return "", errors.New("transient UnitFileState failure")
				}
				return s.enabled, nil
			},
		}
		if r := Install(ctx, env2, InstallPlan{
			Params: InstallParams{Name: "hy2-r3-2", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		}); r.ExitCode != ExitRolledBack {
			t.Fatalf("Install with post-reload UnitFileState error exit=%d, want %d (stderr=%s)", r.ExitCode, ExitRolledBack, r.Stderr)
		}
		if st := DetectInstanceState(env2.FS, env2.Roots).Status; st != StatusNotInstalled {
			t.Fatalf("after rollback status=%v, want NotInstalled", st)
		}

		// 2a: Uninstall --purge --export-backup with extra file in BinDir must NOT create backup file.
		env3, _ := newTestEnv(t)
		if r := Install(ctx, env3, InstallPlan{
			Params: InstallParams{Name: "hy2-r3-3", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		}); r.ExitCode != ExitOK {
			t.Fatalf("Install exit=%d stderr=%s", r.ExitCode, r.Stderr)
		}
		if err := os.WriteFile(filepath.Join(env3.Roots.BinDir, "extra"), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
		backupPath := filepath.Join(t.TempDir(), "should-not-exist.tgz")
		if r := Uninstall(ctx, env3, UninstallPlan{Purge: true, ExportBackup: backupPath}); r.ExitCode != ExitError {
			t.Fatalf("Uninstall exit=%d, want %d", r.ExitCode, ExitError)
		}
		if _, err := os.Stat(backupPath); !os.IsNotExist(err) {
			t.Fatalf("backup file %s must not be created when BinDir pre-flight fails", backupPath)
		}

		// 2b: Uninstall refuses dangling sing-box symlink in old version dir BEFORE calling systemd stop.
		env4, sd4 := newTestEnv(t)
		env4.PinnedVersion = "1.14.1"
		if r := Install(ctx, env4, InstallPlan{
			Params: InstallParams{Name: "hy2-r3-4", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		}); r.ExitCode != ExitOK {
			t.Fatalf("Install exit=%d stderr=%s", r.ExitCode, r.Stderr)
		}
		oldVerDir := filepath.Join(env4.Roots.BinDir, "versions", "1.13.0")
		if err := os.MkdirAll(oldVerDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), filepath.Join(oldVerDir, "sing-box")); err != nil {
			t.Fatal(err)
		}
		sd4.calls = nil
		if r := Uninstall(ctx, env4, UninstallPlan{Purge: true}); r.ExitCode != ExitError {
			t.Fatalf("Uninstall with dangling symlink in old version dir exit=%d, want %d (stderr=%s)", r.ExitCode, ExitError, r.Stderr)
		}
		if len(sd4.calls) != 0 {
			t.Fatalf("Uninstall must not call systemd before pre-flight fails, got calls=%v", sd4.calls)
		}

		// 4: waitUDPGate rejects probe returning nil after gateCtx deadline has already passed.
		env5, _ := newTestEnv(t)
		env5.UDPReadyTimeout = 15 * time.Millisecond
		env5.UDPReadyInterval = 5 * time.Millisecond
		env5.UDPGate = func(string, int, int, string) error {
			time.Sleep(30 * time.Millisecond)
			return nil
		}
		if err := waitUDPGate(context.Background(), env5, 8443, "/bin/sing-box"); err == nil {
			t.Fatal("waitUDPGate must fail when probe succeeds only after UDPReadyTimeout deadline")
		}
	})

	t.Run("R4 P1-1/2/4: persistent UnitFileState error returns ExitRollbackFailed (5), dangling BinDir symlink rejected, tight deadline rejected", func(t *testing.T) {
		// 1: Persistent UnitFileState error after DaemonReload causes recovery to fail -> must return ExitRollbackFailed (5).
		env1, _ := newTestEnv(t)
		env1.Systemd = &customSystemd{
			onDaemonReload: func(s *customSystemd) error {
				s.loaded = true
				s.enabled = "disabled"
				return nil
			},
			onUnitFileState: func(*customSystemd) (string, error) {
				return "", errors.New("persistent systemd error")
			},
		}
		if r := Install(ctx, env1, InstallPlan{
			Params: InstallParams{Name: "hy2-r4-1", Server: "1.2.3.4", Port: 8443, SNI: "www.bing.com"},
		}); r.ExitCode != ExitRollbackFailed {
			t.Fatalf("persistent recovery failure exit=%d, want %d (stderr=%s)", r.ExitCode, ExitRollbackFailed, r.Stderr)
		}

		// 2: checkHy2BinDirCleanForUninstall rejects a dangling symlink at BinDir root itself.
		danglingBin := filepath.Join(t.TempDir(), "dangling-bindir")
		if err := os.Symlink(filepath.Join(t.TempDir(), "missing-target"), danglingBin); err != nil {
			t.Fatal(err)
		}
		if err := checkHy2BinDirCleanForUninstall(danglingBin); err == nil {
			t.Fatal("checkHy2BinDirCleanForUninstall must reject dangling symlink at BinDir root")
		}

		// 4: waitUDPGate rejects probe returning nil past deadline even when
		// gateCtx.Err() is still nil (deterministic via env.Now clock injection).
		env4, _ := newTestEnv(t)
		curNow := time.Now()
		env4.Now = func() time.Time { return curNow }
		env4.UDPReadyTimeout = 10 * time.Second
		env4.UDPReadyInterval = 5 * time.Millisecond
		var capturedGateCtx context.Context
		env4.Systemd = &customSystemd{
			loaded:  true,
			enabled: "enabled",
			active:  "active",
			pid:     4242,
			onActiveState: func(c context.Context) (string, error) {
				capturedGateCtx = c
				return "active", nil
			},
		}
		probeCalled := false
		env4.UDPGate = func(string, int, int, string) error {
			probeCalled = true
			// Advance clock past the 10s deadline while real wall-clock gateCtx
			// is guaranteed still uncancelled (gateCtx.Err() == nil).
			curNow = curNow.Add(11 * time.Second)
			if capturedGateCtx == nil {
				t.Fatal("expected gateCtx to be captured during ActiveState")
			}
			if capturedGateCtx.Err() != nil {
				t.Fatalf("expected gateCtx.Err() == nil during probe, got %v", capturedGateCtx.Err())
			}
			return nil
		}
		err := waitUDPGate(context.Background(), env4, 8443, "/bin/sing-box")
		if err == nil {
			t.Fatal("waitUDPGate must reject probe completing past deadline even while gateCtx.Err() == nil")
		}
		if errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "exceeded deadline") {
			t.Fatalf("expected clock-deadline branch error (not gateCtx cancellation), got: %v", err)
		}
		if !probeCalled {
			t.Fatal("UDPGate probe must have been invoked to exercise the post-probe deadline check")
		}
	})
}

type customSystemd struct {
	loaded             bool
	enabled            string
	active             string
	pid                int
	onDaemonReload     func(*customSystemd) error
	onUnitFileState    func(*customSystemd) (string, error)
	onSetUnitFileState func(*customSystemd, string) error
	onActiveState      func(context.Context) (string, error)
}

func (c *customSystemd) LoadState(context.Context, string) (bool, error) { return c.loaded, nil }
func (c *customSystemd) UnitFileState(context.Context, string) (string, error) {
	if c.onUnitFileState != nil {
		return c.onUnitFileState(c)
	}
	return c.enabled, nil
}
func (c *customSystemd) SetUnitFileState(_ context.Context, _, want string) error {
	if c.onSetUnitFileState != nil {
		return c.onSetUnitFileState(c, want)
	}
	c.enabled = want
	return nil
}
func (c *customSystemd) DaemonReload(context.Context) error {
	if c.onDaemonReload != nil {
		return c.onDaemonReload(c)
	}
	return nil
}
func (c *customSystemd) Start(context.Context, string) error {
	c.loaded = true
	c.active = "active"
	return nil
}
func (c *customSystemd) Stop(context.Context, string) error { c.active = "inactive"; return nil }
func (c *customSystemd) Restart(context.Context, string) error {
	c.loaded = true
	c.active = "active"
	return nil
}
func (c *customSystemd) ActiveState(ctx context.Context, _ string) (string, error) {
	if c.onActiveState != nil {
		return c.onActiveState(ctx)
	}
	return c.active, nil
}
func (c *customSystemd) MainPID(context.Context, string) (int, error) { return c.pid, nil }
