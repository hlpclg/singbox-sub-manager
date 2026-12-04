package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hlpclg/singbox-sub-manager/internal/hostlock"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/role"
)

func TestNodeServiceInstall_CohostRoleAndPort(t *testing.T) {
	t.Run("StatusYes rejects default port 443 and explicit 80/443 in precheck without locking", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			args []string
		}{
			{"default port 443", []string{"node", "service", "install", "--name", "co1", "--server", "1.2.3.4"}},
			{"explicit port 443", []string{"node", "service", "install", "--name", "co1", "--server", "1.2.3.4", "--port", "443"}},
			{"explicit port 80", []string{"node", "service", "install", "--name", "co1", "--server", "1.2.3.4", "--port", "80"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				log := installFakeRuntime(t, fakeRuntimeOpts{roles: []role.Status{role.StatusYes}})
				var out, errb bytes.Buffer
				if code := run(tc.args, &out, &errb); code != 1 {
					t.Fatalf("exit = %d, want 1 (stdout=%q stderr=%q)", code, out.String(), errb.String())
				}
				for _, e := range log.list() {
					if strings.HasPrefix(e, "lock:") {
						t.Fatalf("must not take lock when port 80/443 rejected in precheck: %v", log.list())
					}
				}
			})
		}
	})

	t.Run("StatusYes allows port 8443, preserves real InstallOutput block on stdout, and prints local hint to stderr", func(t *testing.T) {
		_ = installFakeRuntime(t, fakeRuntimeOpts{roles: []role.Status{role.StatusYes, role.StatusYes}})
		wantStdout := realitynode.InstallOutput(realitynode.RegisterParams{
			Server:     "1.2.3.4",
			ListenPort: 8443,
			UUID:       "11111111-1111-4111-8111-111111111111",
			PublicKey:  "pubkey",
			ShortID:    "01234567",
			SNI:        "example.com",
			Name:       "co1",
		})
		baseRT := newServiceRuntime()
		newServiceRuntime = func() serviceRuntime {
			rt := baseRT
			rt.runInstall = func(ctx context.Context, env *realitynode.Env, plan realitynode.InstallPlan) realitynode.Result {
				return realitynode.Result{Stdout: wantStdout}
			}
			return rt
		}
		var out, errb bytes.Buffer
		code := run([]string{"node", "service", "install", "--name", "co1", "--server", "1.2.3.4", "--port", "8443", "--sni", "example.com"}, &out, &errb)
		if code != 0 {
			t.Fatalf("exit = %d, want 0 (stderr=%q)", code, errb.String())
		}
		if out.String() != wantStdout {
			t.Fatalf("stdout mismatch:\ngot:  %q\nwant: %q", out.String(), wantStdout)
		}
		// Exactly one non-comment executable line on stdout, and it is an add command.
		var execLines []string
		for _, l := range strings.Split(strings.TrimRight(out.String(), "\n"), "\n") {
			if !strings.HasPrefix(l, "#") {
				execLines = append(execLines, l)
			}
		}
		if len(execLines) != 1 || !strings.HasPrefix(execLines[0], "sudo proxyctl node add --publish --min-version v0.10.0") {
			t.Fatalf("unexpected executable lines on stdout: %v", execLines)
		}
		if !strings.Contains(errb.String(), "directly on this host") {
			t.Fatalf("stderr = %q, want cohost local execution hint", errb.String())
		}
	})

	t.Run("StatusUncertain rejected without locking", func(t *testing.T) {
		log := installFakeRuntime(t, fakeRuntimeOpts{roles: []role.Status{role.StatusUncertain}})
		var out, errb bytes.Buffer
		if code := run([]string{"node", "service", "install", "--name", "co1", "--server", "1.2.3.4", "--port", "8443"}, &out, &errb); code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		for _, e := range log.list() {
			if strings.HasPrefix(e, "lock:") {
				t.Fatalf("must not take lock on StatusUncertain: %v", log.list())
			}
		}
	})
}

func TestNodeServiceInstall_LockTimeoutAndCancel(t *testing.T) {
	t.Run("lock timeout returns 1 without starting transaction", func(t *testing.T) {
		log := installFakeRuntime(t, fakeRuntimeOpts{
			roles:      []role.Status{role.StatusYes, role.StatusYes},
			acquireErr: context.DeadlineExceeded,
		})
		var out, errb bytes.Buffer
		code := run([]string{"node", "service", "install", "--name", "co1", "--server", "1.2.3.4", "--port", "8443", "--sni", "example.com"}, &out, &errb)
		if code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		for _, e := range log.list() {
			if e == "download" {
				t.Fatalf("transaction must not start on lock timeout: %v", log.list())
			}
		}
	})

	t.Run("context cancel during lock wait returns 1", func(t *testing.T) {
		log := installFakeRuntime(t, fakeRuntimeOpts{
			roles:      []role.Status{role.StatusYes, role.StatusYes},
			acquireErr: context.Canceled,
		})
		var out, errb bytes.Buffer
		code := run([]string{"node", "service", "install", "--name", "co1", "--server", "1.2.3.4", "--port", "8443", "--sni", "example.com"}, &out, &errb)
		if code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		if !strings.Contains(errb.String(), "another operation is in progress") {
			t.Fatalf("stderr = %q, want lock error (events=%v)", errb.String(), log.list())
		}
	})
}

func TestNodeServiceReinstall_CohostRoleAndPort(t *testing.T) {
	makeReinstallRuntime := func(t *testing.T, roots realitynode.Roots, fsys realitynode.StateFS, roles []role.Status, acquireErr error, lockCalled *bool) {
		t.Helper()
		orig := newServiceRuntime
		t.Cleanup(func() { newServiceRuntime = orig })
		roleIdx := 0
		newServiceRuntime = func() serviceRuntime {
			return serviceRuntime{
				geteuid: func() int { return 0 },
				detectRole: func() role.Result {
					r := roles[len(roles)-1]
					if roleIdx < len(roles) {
						r = roles[roleIdx]
						roleIdx++
					}
					return role.Result{Status: r}
				},
				acquire: func(ctx context.Context, levels ...hostlock.Level) (*hostlock.Lease, error) {
					*lockCalled = true
					if acquireErr != nil {
						return nil, acquireErr
					}
					return &hostlock.Lease{}, nil
				},
				newEnv: func() *realitynode.Env {
					return &realitynode.Env{
						Roots:            roots,
						FS:               fsys,
						GOOS:             "linux",
						GOARCH:           "amd64",
						SystemdAvailable: func() bool { return true },
						OSRelease:        func() (string, string, error) { return "debian", "12", nil },
						CheckDiskSpace:   func(string, uint64) error { return nil },
						CheckPortBindable: func(int) (bool, string) {
							return true, ""
						},
					}
				},
				newContext: func() (context.Context, context.CancelFunc) {
					return context.WithCancel(context.Background())
				},
			}
		}
	}

	t.Run("StatusYes rejects historical 80 and 443 instances before locking with purge guidance", func(t *testing.T) {
		for _, port := range []int{80, 443} {
			roots, fsys := makeRealityInstanceFixture(t, realitynode.ManifestStateUninstalled, port)
			lockCalled := false
			makeReinstallRuntime(t, roots, fsys, []role.Status{role.StatusYes}, nil, &lockCalled)
			var out, errb bytes.Buffer
			if code := run([]string{"node", "service", "reinstall"}, &out, &errb); code != 1 {
				t.Fatalf("port %d: exit = %d, want 1 (stderr=%q)", port, code, errb.String())
			}
			if lockCalled {
				t.Fatalf("port %d: must not take lock when rejected in precheck", port)
			}
			if !strings.Contains(errb.String(), "uninstall --purge") {
				t.Fatalf("port %d: stderr = %q, want uninstall --purge guidance (reinstall rejects --port)", port, errb.String())
			}
		}
	})

	t.Run("StatusYes rejects unreadable listen_port before locking", func(t *testing.T) {
		roots, fsys := makeRealityInstanceFixture(t, realitynode.ManifestStateInstalled, 8443)
		origRead := fsys.ReadFile
		readCalls := 0
		fsys.ReadFile = func(p string) ([]byte, error) {
			if p == roots.Instance {
				readCalls++
				// Let PrecheckReinstall read instance.json once; fail on the precheck cohost port read.
				if readCalls > 1 {
					return nil, errors.New("permission denied")
				}
			}
			return origRead(p)
		}
		lockCalled := false
		makeReinstallRuntime(t, roots, fsys, []role.Status{role.StatusYes}, nil, &lockCalled)
		var out, errb bytes.Buffer
		if code := run([]string{"node", "service", "reinstall"}, &out, &errb); code != 1 {
			t.Fatalf("exit = %d, want 1 (stderr=%q)", code, errb.String())
		}
		if lockCalled {
			t.Fatalf("must not take lock when listen_port is unreadable")
		}
		if !strings.Contains(errb.String(), "cannot verify Reality instance listen_port") {
			t.Fatalf("stderr = %q, want unreadable listen_port error", errb.String())
		}
	})

	t.Run("StatusYes recheck under lock rejects historical 443 when role flips to StatusYes", func(t *testing.T) {
		roots, fsys := makeRealityInstanceFixture(t, realitynode.ManifestStateUninstalled, 443)
		lockCalled := false
		makeReinstallRuntime(t, roots, fsys, []role.Status{role.StatusNo, role.StatusYes}, nil, &lockCalled)
		var out, errb bytes.Buffer
		if code := run([]string{"node", "service", "reinstall"}, &out, &errb); code != 1 {
			t.Fatalf("exit = %d, want 1 (stderr=%q)", code, errb.String())
		}
		if !lockCalled {
			t.Fatalf("expected precheck with StatusNo to reach lock and reject under lock when role became StatusYes")
		}
		if !strings.Contains(errb.String(), "conflicts with the local subscription center") {
			t.Fatalf("stderr = %q, want port conflict reason from under-lock recheck", errb.String())
		}
	})

	t.Run("StatusYes allows 8443 instance and prints local hint on reinstall success", func(t *testing.T) {
		roots, fsys := makeRealityInstanceFixture(t, realitynode.ManifestStateInstalled, 8443)
		wantStdout := realitynode.ReinstallFromInstalledOutput(realitynode.RegisterParams{
			Server:     "1.2.3.4",
			ListenPort: 8443,
			UUID:       "11111111-1111-4111-8111-111111111111",
			PublicKey:  "pubkey",
			ShortID:    "01234567",
			SNI:        "example.com",
			Name:       "R1",
		})
		lockCalled := false
		makeReinstallRuntime(t, roots, fsys, []role.Status{role.StatusYes, role.StatusYes}, nil, &lockCalled)
		baseRT := newServiceRuntime()
		newServiceRuntime = func() serviceRuntime {
			rt := baseRT
			rt.runReinstall = func(ctx context.Context, env *realitynode.Env, plan realitynode.ReinstallPlan) realitynode.Result {
				return realitynode.Result{Stdout: wantStdout}
			}
			return rt
		}
		var out, errb bytes.Buffer
		if code := run([]string{"node", "service", "reinstall"}, &out, &errb); code != 0 {
			t.Fatalf("exit = %d, want 0 (stderr=%q)", code, errb.String())
		}
		if !lockCalled {
			t.Fatalf("expected lock to be acquired")
		}
		if out.String() != wantStdout {
			t.Fatalf("stdout mismatch:\ngot:  %q\nwant: %q", out.String(), wantStdout)
		}
		if !strings.Contains(errb.String(), "directly on this host") {
			t.Fatalf("stderr = %q, want cohost local execution hint", errb.String())
		}
	})

	t.Run("StatusYes allows keep-identity 8443 instance and preserves ReinstallFromUninstalledOutput with local hint", func(t *testing.T) {
		roots, fsys := makeRealityInstanceFixture(t, realitynode.ManifestStateUninstalled, 8443)
		wantStdout := realitynode.ReinstallFromUninstalledOutput(realitynode.RegisterParams{
			Server:     "1.2.3.4",
			ListenPort: 8443,
			UUID:       "11111111-1111-4111-8111-111111111111",
			PublicKey:  "pubkey",
			ShortID:    "01234567",
			SNI:        "example.com",
			Name:       "R1",
		})
		lockCalled := false
		makeReinstallRuntime(t, roots, fsys, []role.Status{role.StatusYes, role.StatusYes}, nil, &lockCalled)
		baseRT := newServiceRuntime()
		newServiceRuntime = func() serviceRuntime {
			rt := baseRT
			rt.runReinstall = func(ctx context.Context, env *realitynode.Env, plan realitynode.ReinstallPlan) realitynode.Result {
				return realitynode.Result{Stdout: wantStdout}
			}
			return rt
		}
		var out, errb bytes.Buffer
		if code := run([]string{"node", "service", "reinstall"}, &out, &errb); code != 0 {
			t.Fatalf("exit = %d, want 0 (stderr=%q)", code, errb.String())
		}
		if !lockCalled {
			t.Fatalf("expected lock to be acquired")
		}
		if out.String() != wantStdout {
			t.Fatalf("stdout mismatch:\ngot:  %q\nwant: %q", out.String(), wantStdout)
		}
		var execLines []string
		for _, l := range strings.Split(strings.TrimRight(out.String(), "\n"), "\n") {
			if !strings.HasPrefix(l, "#") {
				execLines = append(execLines, l)
			}
		}
		if len(execLines) != 1 || !strings.HasPrefix(execLines[0], "sudo proxyctl node enable --publish --min-version v0.10.0") {
			t.Fatalf("keep-identity reinstall stdout must have single executable enable command, got: %v", execLines)
		}
		if !strings.Contains(errb.String(), "directly on this host") {
			t.Fatalf("stderr = %q, want cohost local execution hint", errb.String())
		}
	})

	t.Run("StatusYes allows 8443 instance and reaches lock (timeout/cancel returns 1)", func(t *testing.T) {
		roots, fsys := makeRealityInstanceFixture(t, realitynode.ManifestStateUninstalled, 8443)
		for _, aErr := range []error{context.DeadlineExceeded, context.Canceled} {
			lockCalled := false
			makeReinstallRuntime(t, roots, fsys, []role.Status{role.StatusYes}, aErr, &lockCalled)
			var out, errb bytes.Buffer
			if code := run([]string{"node", "service", "reinstall"}, &out, &errb); code != 1 {
				t.Fatalf("err=%v: exit = %d, want 1", aErr, code)
			}
			if !lockCalled {
				t.Fatalf("err=%v: expected 8443 reinstall precheck to pass and attempt lock", aErr)
			}
		}
	})
}

func TestNodeMenu_CohostInstallAndReinstall(t *testing.T) {
	t.Run("StatusYes install defaults to 8443 and dispatches --port 8443", func(t *testing.T) {
		m := newMenuFixture(t, "1", "1", "co-reality", "", "", "", "y").withRole(role.StatusYes)
		code, out, errb := m.run()
		if code != 0 {
			t.Fatalf("code=%d stderr=%q out=%q", code, errb, out)
		}
		if len(m.dispatched) != 1 {
			t.Fatalf("dispatched = %v, want 1 command", m.dispatched)
		}
		got := m.dispatchedLine(0)
		if !strings.Contains(got, "--port 8443") {
			t.Fatalf("dispatched = %q, want --port 8443 default on subscription center", got)
		}
	})

	t.Run("StatusYes install rejects 80 and 443 before confirmation without dispatching", func(t *testing.T) {
		for _, badPort := range []string{"80", "443"} {
			m := newMenuFixture(t, "1", "1", "co-reality", "", badPort, "", "y").withRole(role.StatusYes)
			code, _, errb := m.run()
			if code == 0 {
				t.Fatalf("port %s: expected non-zero exit on subscription center", badPort)
			}
			if len(m.dispatched) != 0 {
				t.Fatalf("port %s: must not dispatch when rejected before confirmation: %v", badPort, m.dispatched)
			}
			if !strings.Contains(errb, "80") && !strings.Contains(errb, "443") {
				t.Fatalf("port %s: stderr = %q, want port conflict message", badPort, errb)
			}
		}
	})

	t.Run("StatusYes historical 80/443 or unreadable port blocks reinstall item with clear reason", func(t *testing.T) {
		for _, port := range []int{80, 443} {
			m := newMenuFixture(t, "0").withRole(role.StatusYes).withState(realitynode.StatusInstalled)
			p := port
			m.env.instancePort = func() (int, error) { return p, nil }
			_, out, _ := m.run()
			line := lineWith(out, "3)")
			if !strings.Contains(line, "不可用") || !strings.Contains(line, "80/443") {
				t.Fatalf("port %d: expected item 3) blocked with 80/443 reason, got %q", port, line)
			}
		}
		mErr := newMenuFixture(t, "0").withRole(role.StatusYes).withState(realitynode.StatusInstalled)
		mErr.env.instancePort = func() (int, error) { return 0, errors.New("corrupt instance.json") }
		_, outErr, _ := mErr.run()
		if line := lineWith(outErr, "3)"); !strings.Contains(line, "不可用") || !strings.Contains(line, "监听端口") {
			t.Fatalf("unreadable port: expected item 3) blocked with port error reason, got %q", line)
		}
	})

	t.Run("StatusUncertain blocks both install and reinstall items", func(t *testing.T) {
		m := newMenuFixture(t, "0").withRole(role.StatusUncertain, "missing install.json").withState(realitynode.StatusNotInstalled)
		_, out, _ := m.run()
		if line := lineWith(out, "1)"); !strings.Contains(line, "不可用") || !strings.Contains(line, "不确定") {
			t.Fatalf("expected item 1) blocked on StatusUncertain, got %q", line)
		}
		m2 := newMenuFixture(t, "0").withRole(role.StatusUncertain, "missing install.json").withState(realitynode.StatusInstalled)
		_, out2, _ := m2.run()
		if line := lineWith(out2, "3)"); !strings.Contains(line, "不可用") || !strings.Contains(line, "不确定") {
			t.Fatalf("expected item 3) blocked on StatusUncertain, got %q", line)
		}
	})
}
