package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/health"
	"github.com/hlpclg/singbox-sub-manager/internal/health/remote"
	"github.com/hlpclg/singbox-sub-manager/internal/hy2node"
	"github.com/hlpclg/singbox-sub-manager/internal/nodes"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/role"
)

var (
	healthResolveConfig    = health.ResolveConfig
	healthAllChecks        func() []health.Check
	healthDetectComponents = role.ProdHostComponents
	healthReadRealityInfo  = func() (role.RealityRuntimeInfo, bool) {
		return role.ReadRealityRuntimeInfo(realitynode.OSStateFS(), realitynode.ProdRoots())
	}
	healthReadHy2Info = func() (role.Hy2RuntimeInfo, bool) {
		return role.ReadHy2RuntimeInfo(hy2node.OSStateFS(), hy2node.ProdRoots())
	}
	healthResolveSingbox = func() (string, error) {
		return role.ResolveSingboxRuntimeWithHy2(
			realitynode.OSStateFS(), realitynode.ProdRoots(),
			hy2node.OSStateFS(), hy2node.ProdRoots(),
			exec.LookPath,
		)
	}
	healthDefaultNodesPath = defaultNodesPath
)

func componentSpecFromHost(c role.HostComponents) health.ComponentSpec {
	spec := health.ComponentSpec{
		CenterEnabled:    c.CenterEnabled(),
		CenterUncertain:  c.Center.Status == role.StatusUncertain,
		CenterReasons:    c.Center.Reasons,
		RealityEnabled:   c.RealityEnabled(),
		RealityInstalled: c.Reality.Status == realitynode.StatusInstalled,
		RealityFailed:    c.Reality.Status == realitynode.StatusInconsistent || c.Reality.Status == realitynode.StatusUnfinishedTxn,
		Hy2Enabled:       c.Hy2Enabled(),
		Hy2Installed:     c.Hy2.Status == hy2node.StatusInstalled,
		Hy2Failed:        c.Hy2.Status == hy2node.StatusInconsistent || c.Hy2.Status == hy2node.StatusUnfinishedTxn,
	}
	switch c.Reality.Status {
	case realitynode.StatusUnfinishedTxn:
		spec.RealityReason = "unfinished reality transaction (run 'proxyctl node service recover')"
	case realitynode.StatusInconsistent:
		if len(c.Reality.Reasons) > 0 {
			spec.RealityReason = strings.Join(c.Reality.Reasons, "; ")
		} else {
			spec.RealityReason = "reality instance state is inconsistent"
		}
	}
	switch c.Hy2.Status {
	case hy2node.StatusUnfinishedTxn:
		spec.Hy2Reason = "unfinished hysteria2 transaction (run 'proxyctl node service recover --type hysteria2')"
	case hy2node.StatusInconsistent:
		if len(c.Hy2.Reasons) > 0 {
			spec.Hy2Reason = strings.Join(c.Hy2.Reasons, "; ")
		} else {
			spec.Hy2Reason = "hysteria2 instance state is inconsistent"
		}
	}
	return spec
}

// populateComponentHealthConfig populates host-role and installed node
// runtime fields on cfg using caller-supplied paths and runtime info readers.
func populateComponentHealthConfig(
	cfg *health.Config,
	components role.HostComponents,
	nodesPath string,
	readRealityInfo func() (role.RealityRuntimeInfo, bool),
	readHy2Info func() (role.Hy2RuntimeInfo, bool),
) {
	if healthAllChecks == nil {
		if components.CenterEnabled() {
			cfg.UninitializedSubscription, cfg.SubscriptionStateError = health.EvaluateSubscriptionState(
				components.Center.Status == role.StatusYes,
				nodesPath,
			)
		} else {
			// Pure node or empty host has no /var/www/proxy-sub; check root filesystem.
			cfg.SubscriptionRoot = "/"
		}
	}
	if components.Reality.Status == realitynode.StatusInstalled {
		if info, ok := readRealityInfo(); ok {
			cfg.RealityPort = info.ListenPort
			cfg.RealityConfig = info.ConfigPath
			cfg.RealitySingboxBin = info.SingboxBin
		}
	}
	if components.Hy2.Status == hy2node.StatusInstalled {
		if info, ok := readHy2Info(); ok {
			cfg.Hy2Port = info.ListenPort
			cfg.Hy2Config = info.ConfigPath
			cfg.Hy2SingboxBin = info.SingboxBin
		}
	}
}

func cmdHealth(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	fs.SetOutput(stderr)

	jsonFlag := fs.Bool("json", false, "output JSON report")
	verbose := fs.Bool("verbose", false, "show per-check timing")
	domain := fs.String("domain", "", "override domain for checks")
	remoteHealth := fs.Bool("remote", false, "run remote health checks on nodes")
	nodesPath := fs.String("nodes", defaultNodesPath, "node configuration file")

	if err := fs.Parse(args); err != nil {
		return 3
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "error: unexpected arguments after flags")
		return 3
	}

	cfg := healthResolveConfig(*domain, nil)
	components := healthDetectComponents()

	var checks []health.Check
	if healthAllChecks != nil {
		checks = healthAllChecks()
	} else {
		checks = health.ChecksForComponents(componentSpecFromHost(components))
	}
	populateComponentHealthConfig(&cfg, components, healthDefaultNodesPath, healthReadRealityInfo, healthReadHy2Info)

	concurrentIDs := health.ConcurrentIDsForComponents()

	if *remoteHealth {
		cfg.Timeouts.Overall = 60 * time.Second
		ns, _, err := nodes.Load(*nodesPath)
		if err != nil {
			if cfg.SubscriptionStateError == "" {
				fmt.Fprintf(stderr, "error: failed to load remote nodes: %v\n", err)
				return 3
			}
		} else {
			singboxBin, binErr := healthResolveSingbox()
			if binErr != nil {
				checks = append(checks, health.RemoteRuntimeMissingCheck())
			} else {
				enabledNodes := nodes.Enabled(ns)
				for _, n := range enabledNodes {
					c := remote.NewNodeCheckWithBinary(n, singboxBin)
					checks = append(checks, c)
					concurrentIDs[c.ID()] = true
				}
			}
		}
	}

	start := time.Now()
	results := health.RunAll(context.Background(), cfg, checks, concurrentIDs)
	report := health.BuildReport(results, start, nil)

	if *jsonFlag {
		if err := health.RenderJSON(stdout, report); err != nil {
			fmt.Fprintln(stderr, "error: failed to write JSON output")
			return 3
		}
	} else {
		health.RenderText(stdout, report, *verbose)
	}

	return health.ExitCode(report.Status)
}
