package health

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/hlpclg/singbox-sub-manager/internal/nodes"
)

// ComponentSpec describes the detected host components (mapped from
// role.HostComponents by the CLI/orchestrator) to drive dynamic health check
// assembly without introducing a package cycle.
type ComponentSpec struct {
	CenterEnabled   bool
	CenterUncertain bool
	CenterReasons   []string

	RealityEnabled   bool
	RealityInstalled bool
	RealityFailed    bool
	RealityReason    string

	Hy2Enabled   bool
	Hy2Installed bool
	Hy2Failed    bool
	Hy2Reason    string
}

// ChecksForComponents assembles the ordered list of health checks matching
// design spec §7.1:
//   - Subscription center (when CenterEnabled): pure-center Caddy/subscription/
//     TLS/DNS/disk checks, plus role.center FAIL when CenterUncertain.
//   - Standalone Reality (when RealityEnabled): service/port/config.reality
//     when Installed; instance.reality FAIL when Inconsistent/UnfinishedTxn.
//   - Pure node host (!CenterEnabled): skips subscription center checks and
//     appends disk.space.
func ChecksForComponents(spec ComponentSpec) []Check {
	var checks []Check

	if spec.CenterEnabled {
		if spec.CenterUncertain {
			checks = append(checks, roleCenterCheck(spec.CenterReasons))
		}
		checks = append(checks,
			caddyServiceCheck(),
			tcp443Check(),
			tcp80Check(),
			caddyConfigCheck(),
			tokenCheck(),
			httpsCaddyCheck(),
			clashCheck(),
			srCheck(),
			httpsSubscriptionCheck(),
			tlsCertificateCheck(),
			tlsExpiryCheck(),
			dnsCheck(),
			diskCheck(),
		)
	}

	if spec.RealityEnabled {
		switch {
		case spec.RealityInstalled:
			checks = append(checks,
				realityServiceCheck(),
				realityPortCheck(),
				realityConfigCheck(),
			)
		case spec.RealityFailed:
			checks = append(checks, realityInstanceCheck(spec.RealityReason))
		}
	}

	if spec.Hy2Enabled {
		switch {
		case spec.Hy2Installed:
			checks = append(checks,
				hy2ServiceCheck(),
				hy2PortCheck(),
				hy2ConfigCheck(),
			)
		case spec.Hy2Failed:
			checks = append(checks, hy2InstanceCheck(spec.Hy2Reason))
		}
	}

	if !spec.CenterEnabled {
		checks = append(checks, diskCheck())
	}

	return checks
}

// EvaluateSubscriptionState enforces spec §5.3:
//   - Returns (true, "") ONLY when centerYes is true AND nodesPath exists as a
//     regular file AND nodes.Load parses cleanly with 0 enabled nodes.
//   - Returns (false, "<reason>") when !centerYes (StatusUncertain), nodesPath
//     is missing/non-regular, or nodes.Load fails to parse, so all three
//     subscription checks report StatusFail even if stale artifacts exist.
//   - Returns (false, "") when centerYes is true and >=1 enabled node exists.
func EvaluateSubscriptionState(centerYes bool, nodesPath string) (uninitialized bool, stateErr string) {
	if !centerYes {
		return false, "subscription center role uncertain"
	}
	if nodesPath == "" {
		return false, "nodes.conf path unavailable"
	}
	info, err := os.Stat(nodesPath)
	if err != nil || !info.Mode().IsRegular() {
		return false, "nodes.conf missing or unreadable"
	}
	ns, _, err := nodes.Load(nodesPath)
	if err != nil {
		return false, "nodes.conf invalid"
	}
	if len(nodes.Enabled(ns)) == 0 {
		return true, ""
	}
	return false, ""
}

// IsUninitializedSubscription reports whether the host satisfies the strict
// pre-first-publish WARN condition (spec §5.3).
func IsUninitializedSubscription(centerYes bool, nodesPath string) bool {
	uninit, stateErr := EvaluateSubscriptionState(centerYes, nodesPath)
	return uninit && stateErr == ""
}

// ---------------------------------------------------------------------------
// Component-specific checks
// ---------------------------------------------------------------------------

type staticCheck struct {
	id      string
	name    string
	status  Status
	code    string
	message string
}

func (c staticCheck) ID() string   { return c.id }
func (c staticCheck) Name() string { return c.name }
func (c staticCheck) Run(_ context.Context, _ Config) Result {
	return Result{
		ID:      c.id,
		Name:    c.name,
		Status:  c.status,
		Code:    c.code,
		Message: c.message,
	}
}

func roleCenterCheck(reasons []string) Check {
	msg := "subscription center state uncertain"
	if len(reasons) > 0 {
		msg = strings.Join(reasons, "; ")
	}
	return staticCheck{
		id:      "role.center",
		name:    "subscription center role",
		status:  StatusFail,
		message: msg,
	}
}

func realityInstanceCheck(reason string) Check {
	if strings.TrimSpace(reason) == "" {
		reason = "reality instance inconsistent or unfinished transaction"
	}
	return staticCheck{
		id:      "instance.reality",
		name:    "Reality instance",
		status:  StatusFail,
		message: reason,
	}
}

// RemoteRuntimeMissingCheck reports a WARN with CodeRemoteProbeRuntimeMissing
// when --remote is requested on a pure center host with no sing-box binary.
func RemoteRuntimeMissingCheck() Check {
	return staticCheck{
		id:      "remote.runtime",
		name:    "remote probe runtime",
		status:  StatusWarn,
		code:    CodeRemoteProbeRuntimeMissing,
		message: "no sing-box runtime available for remote probe",
	}
}

func realityServiceCheck() Check {
	return serviceCheck{
		id:   "service.reality",
		name: "proxyctl-reality service",
		unit: "proxyctl-reality",
	}
}

type realityPortCheckImpl struct{}

func realityPortCheck() Check             { return realityPortCheckImpl{} }
func (realityPortCheckImpl) ID() string   { return "port.reality" }
func (realityPortCheckImpl) Name() string { return "Reality TCP port" }

func (c realityPortCheckImpl) Run(ctx context.Context, cfg Config) Result {
	addr := cfg.RealityAddr
	if addr == "" {
		if cfg.RealityPort < 1 || cfg.RealityPort > 65535 {
			return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "listen port unavailable"}
		}
		addr = fmt.Sprintf("127.0.0.1:%d", cfg.RealityPort)
	}
	delegate := tcpPortCheck{
		id:          c.ID(),
		name:        c.Name(),
		defaultAddr: addr,
		addrFrom:    func(Config) string { return addr },
	}
	return delegate.Run(ctx, cfg)
}

type realityConfigCheckImpl struct{}

func realityConfigCheck() Check             { return realityConfigCheckImpl{} }
func (realityConfigCheckImpl) ID() string   { return "config.reality" }
func (realityConfigCheckImpl) Name() string { return "Reality config" }

func (c realityConfigCheckImpl) Run(ctx context.Context, cfg Config) Result {
	if ctx.Err() != nil {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "cancelled"}
	}
	if cfg.RealitySingboxBin == "" || cfg.RealityConfig == "" {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "reality binary or config unavailable"}
	}
	timeout := cfg.Timeouts.Command
	if timeout <= 0 {
		timeout = DefaultTimeouts().Command
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res := runnerOf(cfg).Run(cmdCtx, cfg.RealitySingboxBin, "check", "-c", cfg.RealityConfig)
	if res.NotFound {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "sing-box binary not found"}
	}
	if res.ExitCode == 0 && res.Err == nil {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusPass, Message: "valid"}
	}
	return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "invalid config"}
}

func hy2InstanceCheck(reason string) Check {
	if strings.TrimSpace(reason) == "" {
		reason = "hysteria2 instance inconsistent or unfinished transaction"
	}
	return staticCheck{
		id:      "instance.hy2",
		name:    "Hysteria2 instance",
		status:  StatusFail,
		message: reason,
	}
}

func hy2ServiceCheck() Check {
	return serviceCheck{
		id:   "service.hy2",
		name: "proxyctl-hy2 service",
		unit: "proxyctl-hy2",
	}
}

type hy2PortCheckImpl struct{}

func hy2PortCheck() Check             { return hy2PortCheckImpl{} }
func (hy2PortCheckImpl) ID() string   { return "port.hy2" }
func (hy2PortCheckImpl) Name() string { return "Hysteria2 UDP port" }

func (c hy2PortCheckImpl) Run(ctx context.Context, cfg Config) Result {
	if ctx.Err() != nil {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "cancelled"}
	}
	if cfg.Hy2Port < 1 || cfg.Hy2Port > 65535 {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "listen port unavailable"}
	}
	sources := cfg.ProcNetUDP
	if len(sources) == 0 {
		sources = []string{"/proc/net/udp", "/proc/net/udp6"}
	}
	reader := cfg.procReader
	if reader == nil {
		reader = func(path string) (string, error) {
			b, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			return string(b), nil
		}
	}
	allUnreadable := true
	for _, src := range sources {
		if ctx.Err() != nil {
			return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "cancelled"}
		}
		content, err := reader(src)
		if err != nil {
			continue
		}
		allUnreadable = false
		if parseUDPPort(content, cfg.Hy2Port) {
			return Result{ID: c.ID(), Name: c.Name(), Status: StatusPass, Message: "listening"}
		}
	}
	if allUnreadable {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "proc source unavailable"}
	}
	return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "not listening"}
}

type hy2ConfigCheckImpl struct{}

func hy2ConfigCheck() Check             { return hy2ConfigCheckImpl{} }
func (hy2ConfigCheckImpl) ID() string   { return "config.hy2" }
func (hy2ConfigCheckImpl) Name() string { return "Hysteria2 config" }

func (c hy2ConfigCheckImpl) Run(ctx context.Context, cfg Config) Result {
	if ctx.Err() != nil {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "cancelled"}
	}
	if cfg.Hy2SingboxBin == "" || cfg.Hy2Config == "" {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "hysteria2 binary or config unavailable"}
	}
	timeout := cfg.Timeouts.Command
	if timeout <= 0 {
		timeout = DefaultTimeouts().Command
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res := runnerOf(cfg).Run(cmdCtx, cfg.Hy2SingboxBin, "check", "-c", cfg.Hy2Config)
	if res.NotFound {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "sing-box binary not found"}
	}
	if res.ExitCode == 0 && res.Err == nil {
		return Result{ID: c.ID(), Name: c.Name(), Status: StatusPass, Message: "valid"}
	}
	return Result{ID: c.ID(), Name: c.Name(), Status: StatusFail, Message: "invalid config"}
}
