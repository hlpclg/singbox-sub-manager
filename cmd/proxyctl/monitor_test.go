package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/filelock"
	"github.com/hlpclg/singbox-sub-manager/internal/health"
	"github.com/hlpclg/singbox-sub-manager/internal/hy2node"
	"github.com/hlpclg/singbox-sub-manager/internal/monitor"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/role"
)

type monitorRunner struct {
	stdout   string
	unitPID  string
	lastName string
}

func (r monitorRunner) Run(_ context.Context, name string, _ ...string) health.CommandResult {
	if name == "systemctl" {
		return health.CommandResult{Stdout: r.unitPID}
	}
	return health.CommandResult{Stdout: r.stdout}
}

func TestCheckPortOwnerRequiresExactProcessName(t *testing.T) {
	cases := []struct {
		name string
		svc  string
		out  string
		want bool
	}{
		{"caddy helper rejected", "caddy", "LISTEN 0 128 0.0.0.0:443 0.0.0.0:* users:((\"caddy-helper\",pid=1))", false},
		{"caddy exact accepted", "caddy", "LISTEN 0 128 0.0.0.0:443 0.0.0.0:* users:((\"caddy\",pid=1))", true},
		{"not singbox rejected", "sing-box", "UNCONN 0 0 0.0.0.0:443 0.0.0.0:* users:((\"not-sing-box\",pid=1))", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkPortOwner(context.Background(), health.Config{Runner: monitorRunner{stdout: tc.out, unitPID: "1\n"}}, tc.svc)
			if (err == nil) != tc.want {
				t.Fatalf("error=%v, want success=%v", err, tc.want)
			}
		})
	}
}

func TestCheckPortOwnerRequiresSystemdMainPID(t *testing.T) {
	out := `LISTEN 0 128 0.0.0.0:443 0.0.0.0:* users:(("caddy",pid=123,fd=7))`
	if err := checkPortOwner(context.Background(), health.Config{Runner: monitorRunner{stdout: out, unitPID: "456\n"}}, "caddy"); err == nil {
		t.Fatal("same-name process from another unit was accepted")
	}
	if err := checkPortOwner(context.Background(), health.Config{Runner: monitorRunner{stdout: out, unitPID: "123\n"}}, "caddy"); err != nil {
		t.Fatalf("target unit PID was rejected: %v", err)
	}
}

func TestMonitorReality_PortOwnerPrecheck(t *testing.T) {
	cases := []struct {
		name    string
		port    int
		unitPID string
		ssOut   string
		wantOK  bool
	}{
		{
			name:    "stopped service with free port allowed",
			port:    8443,
			unitPID: "0\n",
			ssOut:   "State Recv-Q Send-Q Local Address:Port Peer Address:Port Process\nLISTEN 0 128 0.0.0.0:443 0.0.0.0:* users:((\"caddy\",pid=10,fd=5))\n",
			wantOK:  true,
		},
		{
			name:    "empty MainPID (unknown) with free port rejected",
			port:    8443,
			unitPID: "\n",
			ssOut:   "State Recv-Q Send-Q Local Address:Port Peer Address:Port Process\n",
			wantOK:  false,
		},
		{
			name:    "stopped service with occupied port rejected",
			port:    8443,
			unitPID: "0\n",
			ssOut:   "LISTEN 0 128 0.0.0.0:8443 0.0.0.0:* users:((\"nginx\",pid=99,fd=5))\n",
			wantOK:  false,
		},
		{
			name:    "active service owning all dual-stack sockets allowed",
			port:    8443,
			unitPID: "555\n",
			ssOut: "LISTEN 0 128 0.0.0.0:8443 0.0.0.0:* users:((\"sing-box\",pid=555,fd=7))\n" +
				"LISTEN 0 128 [::]:8443 [::]:* users:((\"sing-box\",pid=555,fd=8))\n",
			wantOK: true,
		},
		{
			name:    "active service with foreign PID on port rejected",
			port:    8443,
			unitPID: "555\n",
			ssOut:   "LISTEN 0 128 0.0.0.0:8443 0.0.0.0:* users:((\"sing-box\",pid=777,fd=7))\n",
			wantOK:  false,
		},
		{
			name:    "active service with unattributable socket (no users) rejected",
			port:    8443,
			unitPID: "555\n",
			ssOut:   "LISTEN 0 128 0.0.0.0:8443 0.0.0.0:*\n",
			wantOK:  false,
		},
		{
			name:    "shared socket with foreign second tuple rejected",
			port:    8443,
			unitPID: "555\n",
			ssOut:   "LISTEN 0 128 0.0.0.0:8443 0.0.0.0:* users:((\"sing-box\",pid=555,fd=7),(\"other\",pid=999,fd=8))\n",
			wantOK:  false,
		},
		{
			name:    "port prefix 84430 does not match 8443",
			port:    8443,
			unitPID: "0\n",
			ssOut:   "LISTEN 0 128 0.0.0.0:84430 0.0.0.0:* users:((\"other\",pid=12,fd=3))\n",
			wantOK:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := health.Config{
				RealityPort: tc.port,
				Runner:      monitorRunner{stdout: tc.ssOut, unitPID: tc.unitPID},
			}
			err := checkPortOwner(context.Background(), cfg, "proxyctl-reality")
			if (err == nil) != tc.wantOK {
				t.Fatalf("checkPortOwner err=%v, wantOK=%v", err, tc.wantOK)
			}
		})
	}

	t.Run("cancelled context fails port owner check", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		cfg := health.Config{
			RealityPort: 8443,
			Runner: funcRunner(func(ctx context.Context, name string, args ...string) health.CommandResult {
				return health.CommandResult{ExitCode: -1, Err: ctx.Err()}
			}),
		}
		if err := checkPortOwner(ctx, cfg, "proxyctl-reality"); err == nil {
			t.Fatal("expected error on cancelled context")
		}
	})
}

func TestMonitorCLI_PureCenterRemoteSkipAndRealityReDetect(t *testing.T) {
	oldRepo := monitorGetRepo
	oldL2 := monitorTryLockL2
	oldL3 := monitorTryLockL3
	oldDetect := monitorDetectComponents
	oldDetectR := monitorDetectReality
	oldReadR := monitorReadRealityInfo
	oldResolveSB := monitorResolveSingbox
	oldRestart := monitorRestartService
	oldResolveCfg := healthResolveConfig
	oldAllChecks := healthAllChecks
	defer func() {
		monitorGetRepo = oldRepo
		monitorTryLockL2 = oldL2
		monitorTryLockL3 = oldL3
		monitorDetectComponents = oldDetect
		monitorDetectReality = oldDetectR
		monitorReadRealityInfo = oldReadR
		monitorResolveSingbox = oldResolveSB
		monitorRestartService = oldRestart
		healthResolveConfig = oldResolveCfg
		healthAllChecks = oldAllChecks
	}()

	dir := t.TempDir()
	repo := monitor.NewStateRepo(filepath.Join(dir, "state.json"), filepath.Join(dir, "paused"))
	st := monitor.InitialState()
	st.Services["proxyctl-reality"] = &monitor.ServiceState{FailureCount: 2}
	if err := repo.Save(st); err != nil {
		t.Fatal(err)
	}

	l3Unlocked := false
	restarted := false
	monitorGetRepo = func() monitor.StateRepo { return repo }
	monitorTryLockL2 = func() (func(), error) { return func() {}, nil }
	monitorTryLockL3 = func() (func(), error) { return func() { l3Unlocked = true }, nil }
	monitorDetectComponents = func() role.HostComponents {
		return role.HostComponents{
			Center:  role.Result{Status: role.StatusYes},
			Reality: realitynode.DetectResult{Status: realitynode.StatusInstalled},
		}
	}
	// Under L3, Reality state changed to UninstalledKeepIdentity -> must skip restart and release L3.
	monitorDetectReality = func() realitynode.DetectResult {
		return realitynode.DetectResult{Status: realitynode.StatusUninstalledKeepIdentity}
	}
	monitorReadRealityInfo = func() (role.RealityRuntimeInfo, bool) {
		return role.RealityRuntimeInfo{ListenPort: 8443, ConfigPath: "/etc/proxyctl-reality/config.json", SingboxBin: "/bin/sing-box"}, true
	}
	monitorResolveSingbox = func() (string, error) { return "", role.ErrSingboxRuntimeNotFound }
	monitorRestartService = func(ctx context.Context, svc string) error {
		restarted = true
		return nil
	}
	healthResolveConfig = func(domain string, _ func(string) ([]byte, error)) health.Config {
		return health.Config{Domain: "sub.example.test", Timeouts: health.DefaultTimeouts()}
	}
	healthAllChecks = func() []health.Check {
		return []health.Check{
			fakeCheck{id: "service.caddy", name: "caddy", status: health.StatusPass},
			fakeCheck{id: "port.tcp443", name: "443", status: health.StatusPass},
			fakeCheck{id: "port.tcp80", name: "80", status: health.StatusPass},
			fakeCheck{id: "service.reality", name: "reality", status: health.StatusFail},
			fakeCheck{id: "port.reality", name: "reality port", status: health.StatusFail},
		}
	}

	var stdout, stderr bytes.Buffer
	code := cmdMonitor(nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (degraded due to skipped reality), stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if restarted {
		t.Fatal("must not restart reality when re-detect under L3 shows state changed")
	}
	if !l3Unlocked {
		t.Fatal("L3 must be released when re-detect skips restart")
	}
	var rep monitor.Report
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if rep.RemoteProbeSkipped != "no_singbox_runtime" {
		t.Errorf("remote_probe_skipped = %q, want no_singbox_runtime", rep.RemoteProbeSkipped)
	}
	loaded, err := repo.Load()
	if err != nil {
		t.Fatal(err)
	}
	rst := loaded.Services["proxyctl-reality"]
	if rst.RecoveryInProgress || !rst.CooldownUntil.IsZero() || rst.FailureCount != 2 {
		t.Fatalf("skipped recovery must not write RecoveryInProgress, CooldownUntil, or increment FailureCount: %+v", rst)
	}
}

func TestMonitorCLI_RealityReReadPropagatesNewPortAndBinary(t *testing.T) {
	oldRepo := monitorGetRepo
	oldL2 := monitorTryLockL2
	oldL3 := monitorTryLockL3
	oldDetect := monitorDetectComponents
	oldDetectR := monitorDetectReality
	oldReadR := monitorReadRealityInfo
	oldResolveSB := monitorResolveSingbox
	oldRestart := monitorRestartService
	oldResolveCfg := healthResolveConfig
	oldAllChecks := healthAllChecks
	defer func() {
		monitorGetRepo = oldRepo
		monitorTryLockL2 = oldL2
		monitorTryLockL3 = oldL3
		monitorDetectComponents = oldDetect
		monitorDetectReality = oldDetectR
		monitorReadRealityInfo = oldReadR
		monitorResolveSingbox = oldResolveSB
		monitorRestartService = oldRestart
		healthResolveConfig = oldResolveCfg
		healthAllChecks = oldAllChecks
	}()

	dir := t.TempDir()
	repo := monitor.NewStateRepo(filepath.Join(dir, "state.json"), filepath.Join(dir, "paused"))
	st := monitor.InitialState()
	st.Services["proxyctl-reality"] = &monitor.ServiceState{FailureCount: 2}
	if err := repo.Save(st); err != nil {
		t.Fatal(err)
	}

	readCalls := 0
	var gotCfgBin string
	l3Unlocked := false
	restarted := false

	monitorGetRepo = func() monitor.StateRepo { return repo }
	monitorTryLockL2 = func() (func(), error) { return func() {}, nil }
	monitorTryLockL3 = func() (func(), error) { return func() { l3Unlocked = true }, nil }
	monitorDetectComponents = func() role.HostComponents {
		return role.HostComponents{
			Center:  role.Result{Status: role.StatusNo},
			Reality: realitynode.DetectResult{Status: realitynode.StatusInstalled},
		}
	}
	monitorDetectReality = func() realitynode.DetectResult {
		return realitynode.DetectResult{Status: realitynode.StatusInstalled}
	}
	monitorReadRealityInfo = func() (role.RealityRuntimeInfo, bool) {
		readCalls++
		if readCalls == 1 {
			return role.RealityRuntimeInfo{ListenPort: 8443, ConfigPath: "/old/config.json", SingboxBin: "/old/sing-box"}, true
		}
		// Under L3, re-read returns updated port 9443 and new private binary.
		return role.RealityRuntimeInfo{ListenPort: 9443, ConfigPath: "/new/config.json", SingboxBin: "/new/sing-box"}, true
	}
	monitorResolveSingbox = func() (string, error) { return "", role.ErrSingboxRuntimeNotFound }
	monitorRestartService = func(ctx context.Context, svc string) error {
		restarted = true
		return nil
	}
	healthResolveConfig = func(domain string, _ func(string) ([]byte, error)) health.Config {
		return health.Config{
			Timeouts: health.DefaultTimeouts(),
			Runner: funcRunner(func(ctx context.Context, name string, args ...string) health.CommandResult {
				if name == "/new/sing-box" {
					gotCfgBin = name
					return health.CommandResult{ExitCode: 0}
				}
				if name == "systemctl" {
					return health.CommandResult{Stdout: "0\n", ExitCode: 0}
				}
				if name == "ss" {
					// Port 8443 is occupied by foreign process, while re-read port 9443 is free!
					return health.CommandResult{Stdout: "LISTEN 0 128 0.0.0.0:8443 0.0.0.0:* users:((\"nginx\",pid=99,fd=5))\n", ExitCode: 0}
				}
				return health.CommandResult{ExitCode: 1}
			}),
		}
	}

	var recheckSeenPort int
	checkPass := 0
	healthAllChecks = func() []health.Check {
		checkPass++
		return []health.Check{
			&dynamicCheck{id: "service.reality", fn: func(cfg health.Config) health.Result {
				if checkPass == 1 {
					return health.Result{ID: "service.reality", Status: health.StatusFail}
				}
				recheckSeenPort = cfg.RealityPort
				return health.Result{ID: "service.reality", Status: health.StatusPass}
			}},
			&dynamicCheck{id: "port.reality", fn: func(cfg health.Config) health.Result {
				if checkPass == 1 {
					return health.Result{ID: "port.reality", Status: health.StatusFail}
				}
				return health.Result{ID: "port.reality", Status: health.StatusPass}
			}},
		}
	}

	var stdout, stderr bytes.Buffer
	code := cmdMonitor(nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0, stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if !restarted || !l3Unlocked {
		t.Fatalf("restarted=%v l3Unlocked=%v, want both true", restarted, l3Unlocked)
	}
	if gotCfgBin != "/new/sing-box" {
		t.Errorf("RunConfigCheck used %q, want re-read /new/sing-box", gotCfgBin)
	}
	if recheckSeenPort != 9443 {
		t.Errorf("recheck saw RealityPort=%d, want re-read 9443", recheckSeenPort)
	}
}

func TestMonitorCLI_RealFlockL3ReleasedOnRestartFailure(t *testing.T) {
	oldRepo := monitorGetRepo
	oldL2 := monitorTryLockL2
	oldL3 := monitorTryLockL3
	oldDetect := monitorDetectComponents
	oldDetectR := monitorDetectReality
	oldReadR := monitorReadRealityInfo
	oldResolveSB := monitorResolveSingbox
	oldRestart := monitorRestartService
	oldResolveCfg := healthResolveConfig
	oldAllChecks := healthAllChecks
	defer func() {
		monitorGetRepo = oldRepo
		monitorTryLockL2 = oldL2
		monitorTryLockL3 = oldL3
		monitorDetectComponents = oldDetect
		monitorDetectReality = oldDetectR
		monitorReadRealityInfo = oldReadR
		monitorResolveSingbox = oldResolveSB
		monitorRestartService = oldRestart
		healthResolveConfig = oldResolveCfg
		healthAllChecks = oldAllChecks
	}()

	dir := t.TempDir()
	l2Path := filepath.Join(dir, "l2.lock")
	l3Path := filepath.Join(dir, "l3.lock")
	repo := monitor.NewStateRepo(filepath.Join(dir, "nested-state", "state.json"), filepath.Join(dir, "nested-state", "paused"))
	st := monitor.InitialState()
	st.Services["proxyctl-reality"] = &monitor.ServiceState{FailureCount: 2}
	if err := repo.Save(st); err != nil {
		t.Fatal(err)
	}

	monitorGetRepo = func() monitor.StateRepo { return repo }
	monitorTryLockL2 = defaultTryLockPath(l2Path)
	monitorTryLockL3 = defaultTryLockPath(l3Path)
	monitorDetectComponents = func() role.HostComponents {
		return role.HostComponents{
			Center:  role.Result{Status: role.StatusNo},
			Reality: realitynode.DetectResult{Status: realitynode.StatusInstalled},
		}
	}
	monitorDetectReality = func() realitynode.DetectResult {
		return realitynode.DetectResult{Status: realitynode.StatusInstalled}
	}
	monitorReadRealityInfo = func() (role.RealityRuntimeInfo, bool) {
		return role.RealityRuntimeInfo{ListenPort: 8443, ConfigPath: "/etc/proxyctl-reality/config.json", SingboxBin: "/bin/sing-box"}, true
	}
	monitorResolveSingbox = func() (string, error) { return "", role.ErrSingboxRuntimeNotFound }
	monitorRestartService = func(ctx context.Context, svc string) error {
		// Verify real L3 flock is actively held during restart.
		probe := filelock.New(l3Path)
		if err := probe.TryLock(); err == nil {
			_ = probe.Unlock()
			t.Error("expected L3 real flock to be held during restart")
		}
		return context.DeadlineExceeded
	}
	healthResolveConfig = func(domain string, _ func(string) ([]byte, error)) health.Config {
		return health.Config{
			Timeouts: health.DefaultTimeouts(),
			Runner: funcRunner(func(ctx context.Context, name string, args ...string) health.CommandResult {
				if name == "systemctl" {
					return health.CommandResult{Stdout: "0\n", ExitCode: 0}
				}
				return health.CommandResult{Stdout: "", ExitCode: 0}
			}),
		}
	}
	healthAllChecks = func() []health.Check {
		return []health.Check{
			fakeCheck{id: "service.reality", name: "reality", status: health.StatusFail},
			fakeCheck{id: "port.reality", name: "reality port", status: health.StatusFail},
		}
	}

	var stdout, stderr bytes.Buffer
	code := cmdMonitor(nil, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit = %d, want 1 (recovery_failed), stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// Real L2 and L3 flocks must both be released on return.
	for name, p := range map[string]string{"L2": l2Path, "L3": l3Path} {
		probe := filelock.New(p)
		if err := probe.TryLock(); err != nil {
			t.Fatalf("%s real flock was not released after restart failure: %v", name, err)
		}
		_ = probe.Unlock()
	}
}

func TestCheckPortOwner_RealityActivePIDWithoutListenerRejected(t *testing.T) {
	cfg := health.Config{
		RealityPort: 8443,
		Runner: funcRunner(func(ctx context.Context, name string, args ...string) health.CommandResult {
			if name == "systemctl" {
				return health.CommandResult{Stdout: "555\n", ExitCode: 0}
			}
			// No listener on 8443
			return health.CommandResult{Stdout: "", ExitCode: 0}
		}),
	}
	if err := checkPortOwner(context.Background(), cfg, "proxyctl-reality"); err == nil {
		t.Fatal("expected checkPortOwner to reject MainPID=555 when port 8443 has no listener")
	}
}

func TestMonitorOrchestrator_RealFlockL3ReleasedOnContextTimeout(t *testing.T) {
	for _, tc := range []struct {
		name           string
		blockInRestart bool
		wantAction     string
	}{
		{name: "restart_timeout", blockInRestart: true, wantAction: "restart_timeout"},
		{name: "recheck_timeout", blockInRestart: false, wantAction: "recheck_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			l3Path := filepath.Join(dir, "l3.lock")
			repo := monitor.NewStateRepo(filepath.Join(dir, "state", "state.json"), filepath.Join(dir, "state", "paused"))
			st := monitor.InitialState()
			st.Services["proxyctl-reality"] = &monitor.ServiceState{FailureCount: 2}
			if err := repo.Save(st); err != nil {
				t.Fatal(err)
			}

			l3HeldDuringOp := false
			orch := &monitor.Orchestrator{
				Repo:               repo,
				UseManagedServices: true,
				ManagedServices:    []string{"proxyctl-reality"},
				RestartTimeout:     60 * time.Millisecond,
				RecheckTimeout:     60 * time.Millisecond,
				Now:                time.Now,
				Checker: &monitor.EligibilityChecker{
					RunConfigCheck: func(context.Context, string) error { return nil },
					CheckPortOwner: func(context.Context, string) error { return nil },
				},
				AcquireServiceLock: func(_ context.Context, svc string) (func(), error) {
					if svc != "proxyctl-reality" {
						return nil, nil
					}
					return defaultTryLockPath(l3Path)()
				},
				RunChecks: func(ctx context.Context, ids ...string) []health.Result {
					if !tc.blockInRestart && len(ids) > 0 {
						probe := filelock.New(l3Path)
						if err := probe.TryLock(); err != nil {
							l3HeldDuringOp = true
						} else {
							_ = probe.Unlock()
						}
						<-ctx.Done()
						return nil
					}
					return []health.Result{
						{ID: "service.reality", Status: health.StatusFail},
						{ID: "port.reality", Status: health.StatusFail},
					}
				},
				Restart: func(ctx context.Context, svc string) error {
					if tc.blockInRestart {
						probe := filelock.New(l3Path)
						if err := probe.TryLock(); err != nil {
							l3HeldDuringOp = true
						} else {
							_ = probe.Unlock()
						}
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
				},
			}

			res := orch.RunOnce(context.Background())
			if !l3HeldDuringOp {
				t.Fatalf("expected real L3 flock to be held during %s", tc.name)
			}
			if res.Report.Actions["proxyctl-reality"] != tc.wantAction {
				t.Fatalf("action = %q, want %q", res.Report.Actions["proxyctl-reality"], tc.wantAction)
			}
			probe := filelock.New(l3Path)
			if err := probe.TryLock(); err != nil {
				t.Fatalf("L3 real flock was not released after %s: %v", tc.name, err)
			}
			_ = probe.Unlock()
		})
	}
}

type funcRunner func(ctx context.Context, name string, args ...string) health.CommandResult

func (f funcRunner) Run(ctx context.Context, name string, args ...string) health.CommandResult {
	return f(ctx, name, args...)
}

type dynamicCheck struct {
	id string
	fn func(cfg health.Config) health.Result
}

func (c *dynamicCheck) ID() string                                             { return c.id }
func (c *dynamicCheck) Name() string                                           { return c.id }
func (c *dynamicCheck) Run(_ context.Context, cfg health.Config) health.Result { return c.fn(cfg) }

func TestMonitor_Hy2PortOwnershipAndL4Lock(t *testing.T) {
	t.Run("proxyctl-hy2 UDP port owner matrix", func(t *testing.T) {
		origInfo := monitorReadHy2Info
		monitorReadHy2Info = func() (role.Hy2RuntimeInfo, bool) {
			return role.Hy2RuntimeInfo{ListenPort: 8443, ConfigPath: "/etc/proxyctl-hy2/config.json"}, true
		}
		defer func() { monitorReadHy2Info = origInfo }()

		cases := []struct {
			name    string
			mainPID string
			ssOut   string
			wantErr bool
		}{
			{"MainPID=0 and UDP port free -> allow", "0\n", "State Recv-Q Send-Q Local Address:Port Peer Address:Port Process\n", false},
			{"MainPID=0 and foreign UDP owner -> reject", "0\n", "UNCONN 0 0 0.0.0.0:8443 0.0.0.0:* users:((\"other\",pid=999,fd=3))\n", true},
			{"MainPID=555 and matching UDP owner -> allow", "555\n", "UNCONN 0 0 0.0.0.0:8443 0.0.0.0:* users:((\"sing-box\",pid=555,fd=7))\n", false},
			{"MainPID=555 and no UDP listener -> reject", "555\n", "State Recv-Q Send-Q Local Address:Port Peer Address:Port Process\n", true},
			{"MainPID=555 and foreign UDP owner -> reject", "555\n", "UNCONN 0 0 0.0.0.0:8443 0.0.0.0:* users:((\"other\",pid=888,fd=7))\n", true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := funcRunner(func(_ context.Context, name string, args ...string) health.CommandResult {
					if name == "systemctl" {
						return health.CommandResult{Stdout: tc.mainPID, ExitCode: 0}
					}
					if name == "ss" {
						return health.CommandResult{Stdout: tc.ssOut, ExitCode: 0}
					}
					return health.CommandResult{ExitCode: 1}
				})
				err := checkPortOwner(context.Background(), health.Config{Runner: r, Hy2Port: 8443}, "proxyctl-hy2")
				if (err != nil) != tc.wantErr {
					t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
				}
			})
		}
	})

	t.Run("L4 real flock is held during proxyctl-hy2 restart and released on timeout", func(t *testing.T) {
		dir := t.TempDir()
		l4Path := filepath.Join(dir, "proxyctl-hysteria2.lock")
		repo := monitor.NewStateRepo(filepath.Join(dir, "state", "state.json"), filepath.Join(dir, "state", "paused"))
		st := monitor.InitialState()
		st.Services["proxyctl-hy2"] = &monitor.ServiceState{FailureCount: 2}
		if err := repo.Save(st); err != nil {
			t.Fatal(err)
		}
		l4HeldDuringOp := false
		orch := &monitor.Orchestrator{
			Repo:               repo,
			UseManagedServices: true,
			ManagedServices:    []string{"proxyctl-hy2"},
			RestartTimeout:     60 * time.Millisecond,
			RecheckTimeout:     60 * time.Millisecond,
			Now:                time.Now,
			Checker: &monitor.EligibilityChecker{
				RunConfigCheck: func(context.Context, string) error { return nil },
				CheckPortOwner: func(context.Context, string) error { return nil },
			},
			AcquireServiceLock: func(_ context.Context, svc string) (func(), error) {
				if svc != "proxyctl-hy2" {
					return nil, nil
				}
				return defaultTryLockPath(l4Path)()
			},
			RunChecks: func(ctx context.Context, ids ...string) []health.Result {
				return []health.Result{
					{ID: "service.hy2", Status: health.StatusFail},
					{ID: "port.hy2", Status: health.StatusFail},
				}
			},
			Restart: func(ctx context.Context, svc string) error {
				probe := filelock.New(l4Path)
				if err := probe.TryLock(); err != nil {
					l4HeldDuringOp = true
				} else {
					_ = probe.Unlock()
				}
				<-ctx.Done()
				return ctx.Err()
			},
		}
		res := orch.RunOnce(context.Background())
		if !l4HeldDuringOp {
			t.Fatal("expected real L4 flock to be held during proxyctl-hy2 restart")
		}
		if res.Report.Actions["proxyctl-hy2"] != "restart_timeout" {
			t.Fatalf("action = %q, want restart_timeout", res.Report.Actions["proxyctl-hy2"])
		}
		probe := filelock.New(l4Path)
		if err := probe.TryLock(); err != nil {
			t.Fatalf("L4 real flock was not released after timeout: %v", err)
		}
		_ = probe.Unlock()
	})
}

func TestMonitorCLI_ComponentConfigPaths(t *testing.T) {
	oldRepo := monitorGetRepo
	oldL2 := monitorTryLockL2
	oldDetect := monitorDetectComponents
	oldReadR := monitorReadRealityInfo
	oldReadH := monitorReadHy2Info
	oldResolveSB := monitorResolveSingbox
	oldResolveCfg := healthResolveConfig
	oldAllChecks := healthAllChecks
	oldMonitorNodes := monitorNodesPath
	oldHealthNodes := healthDefaultNodesPath
	defer func() {
		monitorGetRepo = oldRepo
		monitorTryLockL2 = oldL2
		monitorDetectComponents = oldDetect
		monitorReadRealityInfo = oldReadR
		monitorReadHy2Info = oldReadH
		monitorResolveSingbox = oldResolveSB
		healthResolveConfig = oldResolveCfg
		healthAllChecks = oldAllChecks
		monitorNodesPath = oldMonitorNodes
		healthDefaultNodesPath = oldHealthNodes
	}()

	t.Run("uninitialized center uses monitorNodesPath rather than healthDefaultNodesPath", func(t *testing.T) {
		dir := t.TempDir()
		nodesFile := filepath.Join(dir, "monitor-nodes.conf")
		if err := os.WriteFile(nodesFile, []byte("# schema-version: 2\n"), 0600); err != nil {
			t.Fatal(err)
		}
		monitorNodesPath = nodesFile
		healthDefaultNodesPath = filepath.Join(dir, "nonexistent-health-nodes.conf")
		healthAllChecks = nil

		repo := monitor.NewStateRepo(filepath.Join(dir, "state.json"), filepath.Join(dir, "paused"))
		monitorGetRepo = func() monitor.StateRepo { return repo }
		monitorTryLockL2 = func() (func(), error) { return func() {}, nil }
		monitorDetectComponents = func() role.HostComponents {
			return role.HostComponents{
				Center:  role.Result{Status: role.StatusYes},
				Reality: realitynode.DetectResult{Status: realitynode.StatusNotInstalled},
				Hy2:     hy2node.DetectResult{Status: hy2node.StatusNotInstalled},
			}
		}
		monitorResolveSingbox = func() (string, error) { return "", role.ErrSingboxRuntimeNotFound }
		healthResolveConfig = func(domain string, _ func(string) ([]byte, error)) health.Config {
			return health.Config{
				Domain:           "sub.example.test",
				SubscriptionRoot: dir,
				Token:            "abcdef0123456789abcdef0123456789",
				Timeouts:         health.DefaultTimeouts(),
				Runner:           fakeHealthRunner{},
				DiskFree:         func(string) (uint64, error) { return 10 << 30, nil },
			}
		}

		var stdout, stderr bytes.Buffer
		_ = cmdMonitor(nil, &stdout, &stderr)
		var rep monitor.Report
		if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal report: %v\nraw: %s", err, stdout.String())
		}
		byID := make(map[string]health.Result, len(rep.Checks))
		for _, c := range rep.Checks {
			byID[c.ID] = c
		}
		for _, id := range []string{"subscription.clash", "subscription.sr"} {
			if byID[id].Status != health.StatusWarn || byID[id].Code != health.CodeUninitializedSubscription {
				t.Errorf("%s = %+v, want WARN + %q", id, byID[id], health.CodeUninitializedSubscription)
			}
		}
	})

	t.Run("non-center host checks root filesystem", func(t *testing.T) {
		dir := t.TempDir()
		var statPath string
		healthAllChecks = nil
		repo := monitor.NewStateRepo(filepath.Join(dir, "state.json"), filepath.Join(dir, "paused"))
		monitorGetRepo = func() monitor.StateRepo { return repo }
		monitorTryLockL2 = func() (func(), error) { return func() {}, nil }
		monitorDetectComponents = func() role.HostComponents {
			return role.HostComponents{
				Center:  role.Result{Status: role.StatusNo},
				Reality: realitynode.DetectResult{Status: realitynode.StatusNotInstalled},
				Hy2:     hy2node.DetectResult{Status: hy2node.StatusNotInstalled},
			}
		}
		healthResolveConfig = func(domain string, _ func(string) ([]byte, error)) health.Config {
			return health.Config{
				SubscriptionRoot: "/nonexistent/var/www/proxy-sub",
				Timeouts:         health.DefaultTimeouts(),
				Runner:           fakeHealthRunner{},
				DiskFree: func(p string) (uint64, error) {
					statPath = p
					return 10 << 30, nil
				},
			}
		}

		var stdout, stderr bytes.Buffer
		code := cmdMonitor(nil, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("exit = %d, want 0; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		if statPath != "/" {
			t.Errorf("disk.space checked %q on non-center host, want \"/\"", statPath)
		}
	})
}
