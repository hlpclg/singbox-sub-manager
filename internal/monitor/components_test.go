package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/health"
)

func TestMonitorOrchestrator_DynamicComponentsAndStateCompat(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	t.Run("pure center requires only caddy checks and loads legacy state with sing-box key", func(t *testing.T) {
		dir := t.TempDir()
		statePath := filepath.Join(dir, "state.json")
		pausePath := filepath.Join(dir, "paused")
		// Legacy state file with sing-box + caddy.
		legacy := `{"schema_version":1,"services":{"sing-box":{"failure_count":2},"caddy":{"failure_count":0}}}`
		if err := os.WriteFile(statePath, []byte(legacy), 0600); err != nil {
			t.Fatal(err)
		}
		repo := NewStateRepo(statePath, pausePath)

		o := &Orchestrator{
			Repo:               repo,
			UseManagedServices: true,
			ManagedServices:    []string{"caddy"},
			Now:                func() time.Time { return now },
			RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
				return []health.Result{
					{ID: "service.caddy", Status: health.StatusPass},
					{ID: "port.tcp443", Status: health.StatusPass},
					{ID: "port.tcp80", Status: health.StatusPass},
				}
			},
		}
		res := o.RunOnce(context.Background())
		if res.ExitCode != 0 || res.Report.Status != "healthy" {
			t.Fatalf("got exit=%d status=%q, want 0/healthy", res.ExitCode, res.Report.Status)
		}
		if res.Report.Decisions["caddy"] != "healthy" {
			t.Errorf("decisions = %+v", res.Report.Decisions)
		}
	})

	t.Run("missing required check for enabled component returns exit 3", func(t *testing.T) {
		o := &Orchestrator{
			Repo:               &dummyRepo{state: InitialState()},
			UseManagedServices: true,
			ManagedServices:    []string{"proxyctl-reality"},
			Now:                func() time.Time { return now },
			RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
				return []health.Result{
					{ID: "service.reality", Status: health.StatusPass},
					// missing port.reality
				}
			},
		}
		res := o.RunOnce(context.Background())
		if res.ExitCode != 3 || res.Report.Status != "internal_error" {
			t.Fatalf("got exit=%d status=%q, want 3/internal_error", res.ExitCode, res.Report.Status)
		}
	})

	t.Run("zero managed services succeeds without internal_error even when state dir does not yet exist", func(t *testing.T) {
		missingDir := filepath.Join(t.TempDir(), "nonexistent-var-lib", "singbox-sub-manager")
		repo := NewStateRepo(filepath.Join(missingDir, "monitor-state.json"), filepath.Join(missingDir, "monitor-paused"))
		o := &Orchestrator{
			Repo:               repo,
			UseManagedServices: true,
			ManagedServices:    nil,
			Now:                func() time.Time { return now },
			RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
				return []health.Result{{ID: "disk.space", Status: health.StatusPass}}
			},
		}
		res := o.RunOnce(context.Background())
		if res.ExitCode != 0 || res.Report.Status != "healthy" {
			t.Fatalf("got exit=%d status=%q, want 0/healthy", res.ExitCode, res.Report.Status)
		}
		if _, err := os.Stat(filepath.Join(missingDir, "monitor-state.json")); err != nil {
			t.Fatalf("expected state file to be created on pure node host: %v", err)
		}
	})
}

func TestMonitorReality_LockOrderReDetectAndSkipNoStatePollution(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	seedFailingReality := func() State {
		st := InitialState()
		st.Services["proxyctl-reality"] = &ServiceState{FailureCount: 2}
		return st
	}

	t.Run("successful L3 acquire, preflight, restart, recheck, and release", func(t *testing.T) {
		repo := &dummyRepo{state: seedFailingReality()}
		var events []string
		o := &Orchestrator{
			Repo:               repo,
			UseManagedServices: true,
			ManagedServices:    []string{"proxyctl-reality"},
			Now:                func() time.Time { return now },
			AcquireServiceLock: func(ctx context.Context, svc string) (func(), error) {
				events = append(events, "lock:"+svc)
				return func() { events = append(events, "unlock:"+svc) }, nil
			},
			Checker: &EligibilityChecker{
				RunConfigCheck: func(ctx context.Context, svc string) error {
					events = append(events, "cfg:"+svc)
					return nil
				},
				CheckPortOwner: func(ctx context.Context, svc string) error {
					events = append(events, "port:"+svc)
					return nil
				},
			},
			Restart: func(ctx context.Context, svc string) error {
				events = append(events, "restart:"+svc)
				return nil
			},
			RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
				if len(svcs) > 0 {
					events = append(events, "recheck")
					return []health.Result{
						{ID: "service.reality", Status: health.StatusPass},
						{ID: "port.reality", Status: health.StatusPass},
					}
				}
				return []health.Result{
					{ID: "service.reality", Status: health.StatusFail},
					{ID: "port.reality", Status: health.StatusFail},
				}
			},
		}
		res := o.RunOnce(context.Background())
		if res.ExitCode != 0 || res.Report.Actions["proxyctl-reality"] != "recovered" {
			t.Fatalf("got exit=%d actions=%+v", res.ExitCode, res.Report.Actions)
		}
		wantOrder := []string{"lock:proxyctl-reality", "cfg:proxyctl-reality", "port:proxyctl-reality", "restart:proxyctl-reality", "recheck", "unlock:proxyctl-reality"}
		if strings.Join(events, ",") != strings.Join(wantOrder, ",") {
			t.Fatalf("event order = %v, want %v", events, wantOrder)
		}
		if repo.state.Services["proxyctl-reality"].RecoveryInProgress {
			t.Error("RecoveryInProgress should be false after recovery")
		}
		if repo.state.Services["proxyctl-reality"].FailureCount != 0 {
			t.Errorf("FailureCount = %d, want 0", repo.state.Services["proxyctl-reality"].FailureCount)
		}
	})

	t.Run("L3 busy or state changed skips restart without writing RecoveryInProgress or cooldown", func(t *testing.T) {
		repo := &dummyRepo{state: seedFailingReality()}
		restarted := false
		o := &Orchestrator{
			Repo:               repo,
			UseManagedServices: true,
			ManagedServices:    []string{"proxyctl-reality"},
			Now:                func() time.Time { return now },
			AcquireServiceLock: func(ctx context.Context, svc string) (func(), error) {
				return nil, errors.New("L3 busy")
			},
			Checker: &EligibilityChecker{
				RunConfigCheck: func(ctx context.Context, svc string) error { return nil },
				CheckPortOwner: func(ctx context.Context, svc string) error { return nil },
			},
			Restart: func(ctx context.Context, svc string) error {
				restarted = true
				return nil
			},
			RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
				return []health.Result{
					{ID: "service.reality", Status: health.StatusFail},
					{ID: "port.reality", Status: health.StatusFail},
				}
			},
		}
		res := o.RunOnce(context.Background())
		if restarted {
			t.Fatal("must not restart when AcquireServiceLock fails")
		}
		if !strings.HasPrefix(res.Report.Actions["proxyctl-reality"], "skipped:") {
			t.Errorf("action = %q, want skipped:*", res.Report.Actions["proxyctl-reality"])
		}
		st := repo.state.Services["proxyctl-reality"]
		if st.RecoveryInProgress || !st.CooldownUntil.IsZero() || !st.LastRecoveryAt.IsZero() || st.FailureCount != 2 {
			t.Fatalf("skip must not pollute recovery state or FailureCount: %+v", st)
		}
	})

	t.Run("port owner preflight failure releases L3 and does not write RecoveryInProgress or cooldown", func(t *testing.T) {
		repo := &dummyRepo{state: seedFailingReality()}
		unlocked := false
		restarted := false
		o := &Orchestrator{
			Repo:               repo,
			UseManagedServices: true,
			ManagedServices:    []string{"proxyctl-reality"},
			Now:                func() time.Time { return now },
			AcquireServiceLock: func(ctx context.Context, svc string) (func(), error) {
				return func() { unlocked = true }, nil
			},
			Checker: &EligibilityChecker{
				RunConfigCheck: func(ctx context.Context, svc string) error { return nil },
				CheckPortOwner: func(ctx context.Context, svc string) error { return errors.New("port owned by pid 999") },
			},
			Restart: func(ctx context.Context, svc string) error {
				restarted = true
				return nil
			},
			RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
				return []health.Result{
					{ID: "service.reality", Status: health.StatusFail},
					{ID: "port.reality", Status: health.StatusFail},
				}
			},
		}
		res := o.RunOnce(context.Background())
		if restarted {
			t.Fatal("must not restart when port owner check fails")
		}
		if !unlocked {
			t.Fatal("L3 lock must be released when preflight fails")
		}
		if !strings.HasPrefix(res.Report.Actions["proxyctl-reality"], "preflight_failed:") {
			t.Errorf("action = %q, want preflight_failed:*", res.Report.Actions["proxyctl-reality"])
		}
		st := repo.state.Services["proxyctl-reality"]
		if st.RecoveryInProgress || !st.CooldownUntil.IsZero() || !st.LastRecoveryAt.IsZero() || st.FailureCount != 2 {
			t.Fatalf("preflight failure must not pollute recovery state or FailureCount: %+v", st)
		}
	})

	t.Run("restart timeout and recheck timeout record failure and release L3", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			hangRestart bool
			wantAction  string
		}{
			{"restart timeout", true, "restart_timeout"},
			{"recheck timeout", false, "recheck_timeout"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				repo := &dummyRepo{state: seedFailingReality()}
				unlocked := false
				o := &Orchestrator{
					Repo:               repo,
					UseManagedServices: true,
					ManagedServices:    []string{"proxyctl-reality"},
					Now:                func() time.Time { return now },
					RestartTimeout:     50 * time.Millisecond,
					RecheckTimeout:     50 * time.Millisecond,
					AcquireServiceLock: func(ctx context.Context, svc string) (func(), error) {
						return func() { unlocked = true }, nil
					},
					Checker: &EligibilityChecker{
						RunConfigCheck: func(ctx context.Context, svc string) error { return nil },
						CheckPortOwner: func(ctx context.Context, svc string) error { return nil },
					},
					Restart: func(ctx context.Context, svc string) error {
						if tc.hangRestart {
							<-ctx.Done()
							return ctx.Err()
						}
						return nil
					},
					RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
						if len(svcs) > 0 && !tc.hangRestart {
							<-ctx.Done()
							return nil
						}
						return []health.Result{
							{ID: "service.reality", Status: health.StatusFail},
							{ID: "port.reality", Status: health.StatusFail},
						}
					},
				}
				res := o.RunOnce(context.Background())
				if !unlocked {
					t.Fatal("L3 lock must be released on timeout")
				}
				if res.ExitCode != 1 || res.Report.Actions["proxyctl-reality"] != tc.wantAction {
					t.Fatalf("got exit=%d action=%q, want 1/%q", res.ExitCode, res.Report.Actions["proxyctl-reality"], tc.wantAction)
				}
			})
		}
	})
}

func TestMonitor_RemoteProbeSkippedWhenNoSingboxRuntime(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	o := &Orchestrator{
		Repo:               &dummyRepo{state: InitialState()},
		UseManagedServices: true,
		ManagedServices:    []string{"caddy"},
		Now:                func() time.Time { return now },
		RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
			return []health.Result{
				{ID: "service.caddy", Status: health.StatusPass},
				{ID: "port.tcp443", Status: health.StatusPass},
				{ID: "port.tcp80", Status: health.StatusPass},
			}
		},
		LoadRemoteChecks: func(ctx context.Context) ([]health.Check, error) {
			return nil, ErrNoSingboxRuntime
		},
		RunRemoteChecks: func(ctx context.Context, checks []health.Check) ([]health.Result, error) {
			t.Fatal("RunRemoteChecks must not be called when ErrNoSingboxRuntime")
			return nil, nil
		},
	}
	res := o.RunOnce(context.Background())
	if res.ExitCode != 0 || res.Report.Status != "healthy" {
		t.Fatalf("got exit=%d status=%q, want 0/healthy", res.ExitCode, res.Report.Status)
	}
	if res.Report.RemoteProbeSkipped != "no_singbox_runtime" {
		t.Fatalf("RemoteProbeSkipped = %q, want no_singbox_runtime", res.Report.RemoteProbeSkipped)
	}
	data, err := json.Marshal(res.Report)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"remote_probe_skipped":"no_singbox_runtime"`) {
		t.Errorf("json = %s, want remote_probe_skipped field", data)
	}

	t.Run("remote probe runs normally when sing-box runtime is available", func(t *testing.T) {
		repo := &dummyRepo{state: InitialState()}
		o2 := &Orchestrator{
			Repo:               repo,
			UseManagedServices: true,
			ManagedServices:    []string{"caddy"},
			Now:                func() time.Time { return now },
			RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
				return []health.Result{
					{ID: "service.caddy", Status: health.StatusPass},
					{ID: "port.tcp443", Status: health.StatusPass},
					{ID: "port.tcp80", Status: health.StatusPass},
				}
			},
			LoadRemoteChecks: func(ctx context.Context) ([]health.Check, error) {
				return []health.Check{}, nil
			},
			RunRemoteChecks: func(ctx context.Context, checks []health.Check) ([]health.Result, error) {
				return []health.Result{{ID: "remote.n1", Status: health.StatusPass}}, nil
			},
		}
		r2 := o2.RunOnce(context.Background())
		if r2.ExitCode != 0 || r2.Report.RemoteProbeSkipped != "" || r2.Report.RemoteSummary != "pass:1 warn:0 fail:0" {
			t.Fatalf("got exit=%d skipped=%q summary=%q", r2.ExitCode, r2.Report.RemoteProbeSkipped, r2.Report.RemoteSummary)
		}
	})

	t.Run("remote probe timeout or cancel returns promptly without hanging", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		o3 := &Orchestrator{
			Repo:               &dummyRepo{state: InitialState()},
			UseManagedServices: true,
			ManagedServices:    []string{"caddy"},
			Now:                func() time.Time { return now },
			CheckTimeout:       100 * time.Millisecond,
			RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
				return []health.Result{
					{ID: "service.caddy", Status: health.StatusPass},
					{ID: "port.tcp443", Status: health.StatusPass},
					{ID: "port.tcp80", Status: health.StatusPass},
				}
			},
			LoadRemoteChecks: func(ctx context.Context) ([]health.Check, error) {
				return []health.Check{}, nil
			},
			RunRemoteChecks: func(ctx context.Context, checks []health.Check) ([]health.Result, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}
		start := time.Now()
		r3 := o3.RunOnce(ctx)
		if time.Since(start) > 2*time.Second {
			t.Fatalf("RunOnce hung on cancelled remote probe: %v", time.Since(start))
		}
		if r3.Report.RemoteSummary != "cancelled" {
			t.Errorf("RemoteSummary = %q, want cancelled", r3.Report.RemoteSummary)
		}
	})
}
