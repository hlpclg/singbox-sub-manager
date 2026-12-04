package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/filelock"
	"github.com/hlpclg/singbox-sub-manager/internal/health"
	"github.com/hlpclg/singbox-sub-manager/internal/health/remote"
	"github.com/hlpclg/singbox-sub-manager/internal/hostlock"
	"github.com/hlpclg/singbox-sub-manager/internal/hy2node"
	"github.com/hlpclg/singbox-sub-manager/internal/monitor"
	"github.com/hlpclg/singbox-sub-manager/internal/nodes"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/role"
)

var (
	monitorGetRepo          = defaultMonitorRepo
	monitorTryLockL2        = defaultTryLockPath(hostlock.ProdPaths().L2)
	monitorTryLockL3        = defaultTryLockPath(hostlock.ProdPaths().L3)
	monitorTryLockL4        = defaultTryLockPath(hostlock.ProdPaths().L4)
	monitorDetectComponents = role.ProdHostComponents
	monitorDetectReality    = func() realitynode.DetectResult {
		return realitynode.DetectInstanceState(realitynode.OSStateFS(), realitynode.ProdRoots())
	}
	monitorReadRealityInfo = func() (role.RealityRuntimeInfo, bool) {
		return role.ReadRealityRuntimeInfo(realitynode.OSStateFS(), realitynode.ProdRoots())
	}
	monitorDetectHy2 = func() hy2node.DetectResult {
		return hy2node.DetectInstanceState(hy2node.OSStateFS(), hy2node.ProdRoots())
	}
	monitorReadHy2Info = func() (role.Hy2RuntimeInfo, bool) {
		return role.ReadHy2RuntimeInfo(hy2node.OSStateFS(), hy2node.ProdRoots())
	}
	monitorResolveSingbox = func() (string, error) {
		return role.ResolveSingboxRuntimeWithHy2(
			realitynode.OSStateFS(), realitynode.ProdRoots(),
			hy2node.OSStateFS(), hy2node.ProdRoots(),
			exec.LookPath,
		)
	}
	monitorRestartService = monitor.RestartService
	monitorNodesPath      = defaultNodesPath
)

func defaultMonitorRepo() monitor.StateRepo {
	return monitor.NewStateRepo("/var/lib/singbox-sub-manager/monitor-state.json", "/var/lib/singbox-sub-manager/monitor-paused")
}

func defaultTryLockPath(path string) func() (func(), error) {
	return func() (func(), error) {
		lock := filelock.New(path)
		if err := lock.TryLock(); err != nil {
			return nil, err
		}
		return func() { _ = lock.Unlock() }, nil
	}
}

func cmdMonitor(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(stdout, "usage: proxyctl monitor [pause|resume|status]")
		return 0
	}
	if len(args) == 0 {
		return runMonitorOrchestrator(stdout, stderr)
	}
	if len(args) > 1 {
		fmt.Fprintln(stderr, "usage: proxyctl monitor [pause|resume|status]")
		return 3
	}
	switch args[0] {
	case "pause":
		return cmdMonitorPause(stdout, stderr)
	case "resume":
		return cmdMonitorResume(stdout, stderr)
	case "status":
		return cmdMonitorStatus(stdout, stderr)
	default:
		fmt.Fprintln(stderr, "usage: proxyctl monitor [pause|resume|status]")
		return 3
	}
}

func cmdMonitorPause(stdout, stderr io.Writer) int {
	release, err := monitorTryLockL2()
	if err != nil {
		fmt.Fprintf(stderr, "error acquiring lock: %v\n", err)
		return 3
	}
	defer release()

	repo := monitorGetRepo()
	if err := repo.Pause(); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 3
	}
	fmt.Fprintln(stdout, "monitor paused")
	return 0
}

func cmdMonitorResume(stdout, stderr io.Writer) int {
	release, err := monitorTryLockL2()
	if err != nil {
		fmt.Fprintf(stderr, "error acquiring lock: %v\n", err)
		return 3
	}
	defer release()

	repo := monitorGetRepo()
	if err := repo.Resume(); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 3
	}
	fmt.Fprintln(stdout, "monitor resumed")
	return 0
}

func cmdMonitorStatus(stdout, stderr io.Writer) int {
	// Status reads without lock as per spec
	repo := monitorGetRepo()
	state, err := repo.Load()
	if err != nil {
		fmt.Fprintf(stderr, "error loading state: %v\n", err)
		return 3
	}

	paused, err := repo.IsPaused()
	if err != nil {
		fmt.Fprintf(stderr, "error reading pause marker: %v\n", err)
		return 3
	}

	status := struct {
		Paused bool          `json:"paused"`
		State  monitor.State `json:"state"`
	}{
		Paused: paused,
		State:  state,
	}

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(status); err != nil {
		return 3
	}
	return 0
}

func ssLineMatchesPort(line string, port int) bool {
	fields := strings.Fields(line)
	if len(fields) < 4 {
		return false
	}
	// Skip header lines.
	if fields[0] == "State" || fields[0] == "Netid" {
		return false
	}
	localAddr := fields[3]
	suffix := ":" + strconv.Itoa(port)
	return strings.HasSuffix(localAddr, suffix)
}

func checkPortOwner(ctx context.Context, cfg health.Config, svc string) error {
	var portArgs []string
	if svc == "sing-box" || svc == "proxyctl-hy2" {
		portArgs = []string{"-lnup"}
	} else {
		portArgs = []string{"-lnpt"}
	}

	runner := cfg.Runner
	if runner == nil {
		runner = health.ExecRunner{}
	}
	res := runner.Run(ctx, "ss", portArgs...)
	if res.ExitCode != 0 || res.Err != nil {
		return fmt.Errorf("ss command failed")
	}

	lines := strings.Split(res.Stdout, "\n")

	unit := svc
	unitRes := runner.Run(ctx, "systemctl", "show", "-p", "MainPID", "--value", unit)
	if unitRes.ExitCode != 0 || unitRes.Err != nil {
		return fmt.Errorf("cannot resolve %s MainPID", unit)
	}
	mainPID := strings.TrimSpace(unitRes.Stdout)

	if svc == "proxyctl-reality" || svc == "proxyctl-hy2" {
		targetPort := cfg.RealityPort
		protoLabel := "tcp"
		if svc == "proxyctl-hy2" {
			targetPort = cfg.Hy2Port
			protoLabel = "udp"
		}
		if targetPort < 1 || targetPort > 65535 {
			return fmt.Errorf("invalid %s listen port: %d", svc, targetPort)
		}
		var matching []string
		for _, line := range lines {
			if ssLineMatchesPort(line, targetPort) {
				matching = append(matching, line)
			}
		}
		// Spec §7.3 / §6.2: allow restart when (1) service is stopped (MainPID=0)
		// and target port is free; OR (2) service is active (MainPID>0) and ALL
		// listening sockets on the target port belong to MainPID. Empty or
		// non-numeric MainPID is unattributable and must be rejected.
		if mainPID == "0" {
			if len(matching) == 0 {
				return nil
			}
			return fmt.Errorf("port %s %d is occupied while %s is stopped", protoLabel, targetPort, unit)
		}
		pidNum, pidErr := strconv.Atoi(mainPID)
		if pidErr != nil || pidNum <= 0 {
			return fmt.Errorf("cannot determine valid %s MainPID: %q", unit, mainPID)
		}
		if len(matching) == 0 {
			return fmt.Errorf("port %s %d has no listener while %s MainPID=%s", protoLabel, targetPort, unit, mainPID)
		}
		for _, line := range matching {
			if !ssLineAllOwnedBy(line, "sing-box", mainPID) {
				return fmt.Errorf("port %s %d owned by unknown process or unattributable: %s", protoLabel, targetPort, line)
			}
		}
		return nil
	}

	if mainPID == "" || mainPID == "0" {
		return fmt.Errorf("%s has no MainPID", unit)
	}

	for _, line := range lines {
		if svc == "sing-box" {
			if ssLineMatchesPort(line, 443) {
				if !ssLineHasProcess(line, "sing-box") || !ssLineHasPID(line, mainPID) {
					return fmt.Errorf("port udp 443 owned by unknown process: %s", line)
				}
			}
		} else {
			if ssLineMatchesPort(line, 80) || ssLineMatchesPort(line, 443) {
				if !ssLineHasProcess(line, "caddy") || !ssLineHasPID(line, mainPID) {
					return fmt.Errorf("port tcp 80/443 owned by unknown process: %s", line)
				}
			}
		}
	}

	return nil
}

var ssUserTupleRE = regexp.MustCompile(`\("([^"]+)",pid=([0-9]+)[,)]`)

func ssLineAllOwnedBy(line, process, pid string) bool {
	if !strings.Contains(line, "users:(") {
		return false
	}
	matches := ssUserTupleRE.FindAllStringSubmatch(line, -1)
	if len(matches) == 0 {
		return false
	}
	for _, m := range matches {
		if m[1] != process || m[2] != pid {
			return false
		}
	}
	return true
}

func ssLineHasProcess(line, process string) bool {
	pattern := `users:\(\("` + regexp.QuoteMeta(process) + `",`
	return regexp.MustCompile(pattern).MatchString(line)
}

func ssLineHasPID(line, pid string) bool {
	return regexp.MustCompile(`users:\(\("[^"]+",pid=` + regexp.QuoteMeta(pid) + `[,)\)]`).MatchString(line)
}

func managedServicesForComponents(c role.HostComponents) []string {
	var svcs []string
	if c.CenterEnabled() {
		svcs = append(svcs, "caddy")
	}
	if c.Reality.Status == realitynode.StatusInstalled {
		svcs = append(svcs, "proxyctl-reality")
	}
	if c.Hy2.Status == hy2node.StatusInstalled {
		svcs = append(svcs, "proxyctl-hy2")
	}
	return svcs
}

func runMonitorOrchestrator(stdout, stderr io.Writer) int {
	releaseL2, err := monitorTryLockL2()
	if err != nil {
		fmt.Fprintf(stderr, "error acquiring lock: %v\n", err)
		return 3
	}
	defer releaseL2()

	repo := monitorGetRepo()
	cfg := healthResolveConfig("", nil)
	components := monitorDetectComponents()
	if components.CenterEnabled() && healthAllChecks == nil {
		cfg.UninitializedSubscription, cfg.SubscriptionStateError = health.EvaluateSubscriptionState(
			components.Center.Status == role.StatusYes,
			monitorNodesPath,
		)
	} else if !components.CenterEnabled() && healthAllChecks == nil {
		// Pure node or empty host has no /var/www/proxy-sub; check root filesystem.
		cfg.SubscriptionRoot = "/"
	}
	if components.Reality.Status == realitynode.StatusInstalled {
		if info, ok := monitorReadRealityInfo(); ok {
			cfg.RealityPort = info.ListenPort
			cfg.RealityConfig = info.ConfigPath
			cfg.RealitySingboxBin = info.SingboxBin
		}
	}
	if components.Hy2.Status == hy2node.StatusInstalled {
		if info, ok := monitorReadHy2Info(); ok {
			cfg.Hy2Port = info.ListenPort
			cfg.Hy2Config = info.ConfigPath
			cfg.Hy2SingboxBin = info.SingboxBin
		}
	}

	runner := cfg.Runner
	if runner == nil {
		runner = health.ExecRunner{}
	}

	checker := &monitor.EligibilityChecker{
		RunConfigCheck: func(ctx context.Context, svc string) error {
			switch svc {
			case "sing-box":
				res := runner.Run(ctx, "sing-box", "check", "-c", cfg.SingboxConfig)
				if res.ExitCode != 0 || res.Err != nil {
					return fmt.Errorf("config check failed")
				}
			case "proxyctl-reality":
				if cfg.RealitySingboxBin == "" || cfg.RealityConfig == "" {
					return fmt.Errorf("reality binary or config unavailable")
				}
				res := runner.Run(ctx, cfg.RealitySingboxBin, "check", "-c", cfg.RealityConfig)
				if res.ExitCode != 0 || res.Err != nil {
					return fmt.Errorf("reality config check failed")
				}
			case "proxyctl-hy2":
				if cfg.Hy2SingboxBin == "" || cfg.Hy2Config == "" {
					return fmt.Errorf("hysteria2 binary or config unavailable")
				}
				res := runner.Run(ctx, cfg.Hy2SingboxBin, "check", "-c", cfg.Hy2Config)
				if res.ExitCode != 0 || res.Err != nil {
					return fmt.Errorf("hysteria2 config check failed")
				}
			default:
				res := runner.Run(ctx, "caddy", "validate", "--config", cfg.CaddyConfig, "--adapter", "caddyfile")
				if res.ExitCode != 0 || res.Err != nil {
					return fmt.Errorf("config check failed")
				}
			}
			return nil
		},
		CheckPortOwner: func(ctx context.Context, svc string) error {
			return checkPortOwner(ctx, cfg, svc)
		},
	}

	managed := managedServicesForComponents(components)

	o := &monitor.Orchestrator{
		Repo:               repo,
		Checker:            checker,
		UseManagedServices: true,
		ManagedServices:    managed,
		AcquireServiceLock: func(ctx context.Context, svc string) (func(), error) {
			switch svc {
			case "proxyctl-reality":
				// Spec §7.3: while holding L2, non-blocking TryLock(L3), then
				// re-detect instance state to confirm Installed and re-read
				// listen_port + private sing-box path before eligibility/restart.
				releaseL3, lockErr := monitorTryLockL3()
				if lockErr != nil {
					return nil, fmt.Errorf("L3 busy: %w", lockErr)
				}
				reDetected := monitorDetectReality()
				if reDetected.Status != realitynode.StatusInstalled {
					releaseL3()
					return nil, fmt.Errorf("reality state changed to %v", reDetected.Status)
				}
				info, ok := monitorReadRealityInfo()
				if !ok {
					releaseL3()
					return nil, fmt.Errorf("unable to read trusted reality runtime info")
				}
				cfg.RealityPort = info.ListenPort
				cfg.RealityConfig = info.ConfigPath
				cfg.RealitySingboxBin = info.SingboxBin
				return releaseL3, nil
			case "proxyctl-hy2":
				// Spec §7.3: while holding L2, non-blocking TryLock(L4), then
				// re-detect Hy2 instance state and re-read trusted runtime info.
				releaseL4, lockErr := monitorTryLockL4()
				if lockErr != nil {
					return nil, fmt.Errorf("L4 busy: %w", lockErr)
				}
				reDetected := monitorDetectHy2()
				if reDetected.Status != hy2node.StatusInstalled {
					releaseL4()
					return nil, fmt.Errorf("hysteria2 state changed to %v", reDetected.Status)
				}
				info, ok := monitorReadHy2Info()
				if !ok {
					releaseL4()
					return nil, fmt.Errorf("unable to read trusted hysteria2 runtime info")
				}
				cfg.Hy2Port = info.ListenPort
				cfg.Hy2Config = info.ConfigPath
				cfg.Hy2SingboxBin = info.SingboxBin
				return releaseL4, nil
			default:
				return func() {}, nil
			}
		},
		RunChecks: func(ctx context.Context, svcs ...string) []health.Result {
			var allChecks []health.Check
			if healthAllChecks != nil {
				allChecks = healthAllChecks()
			} else {
				allChecks = health.ChecksForComponents(componentSpecFromHost(components))
			}
			var checks []health.Check
			if len(svcs) == 0 {
				checks = allChecks
			} else {
				want := make(map[string]bool)
				for _, s := range svcs {
					want[s] = true
				}
				for _, c := range allChecks {
					if want[c.ID()] {
						checks = append(checks, c)
					}
				}
			}
			return health.RunAll(ctx, cfg, checks, health.ConcurrentIDsForComponents())
		},
		LoadRemoteChecks: func(ctx context.Context) ([]health.Check, error) {
			singboxBin, binErr := monitorResolveSingbox()
			if binErr != nil {
				return nil, monitor.ErrNoSingboxRuntime
			}
			ns, _, err := nodes.Load(monitorNodesPath)
			if err != nil {
				return nil, err
			}
			var rChecks []health.Check
			for _, n := range nodes.Enabled(ns) {
				rChecks = append(rChecks, remote.NewNodeCheckWithBinary(n, singboxBin))
			}
			return rChecks, nil
		},
		RunRemoteChecks: func(ctx context.Context, checks []health.Check) ([]health.Result, error) {
			concurrent := health.ConcurrentIDsForComponents()
			for _, c := range checks {
				concurrent[c.ID()] = true
			}
			return health.RunAll(ctx, cfg, checks, concurrent), nil
		},
		Restart:      monitorRestartService,
		Now:          time.Now,
		CheckTimeout: 60 * time.Second,
	}

	ctx := context.Background()

	result := o.RunOnce(ctx)

	// Build JSON
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(result.Report); err != nil {
		return 3
	}

	return result.ExitCode
}
