package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hlpclg/singbox-sub-manager/internal/health"
	"github.com/hlpclg/singbox-sub-manager/internal/hy2node"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/role"
)

// fakeCheck implements health.Check for CLI tests to isolate from production.
type fakeCheck struct {
	id     string
	name   string
	status health.Status
}

func (c fakeCheck) ID() string   { return c.id }
func (c fakeCheck) Name() string { return c.name }
func (c fakeCheck) Run(ctx context.Context, cfg health.Config) health.Result {
	return health.Result{
		ID:      c.id,
		Name:    c.name,
		Status:  c.status,
		Message: "fake result",
	}
}

func injectFakeRegistry(status health.Status) func() {
	origResolve := healthResolveConfig
	origChecks := healthAllChecks
	origDetect := healthDetectComponents
	origReadReality := healthReadRealityInfo
	origNodesPath := healthDefaultNodesPath

	healthResolveConfig = func(domain string, _ func(string) ([]byte, error)) health.Config {
		return health.Config{Domain: domain}
	}
	healthDetectComponents = func() role.HostComponents {
		return role.HostComponents{
			Center:  role.Result{Status: role.StatusYes},
			Reality: realitynode.DetectResult{Status: realitynode.StatusNotInstalled},
		}
	}
	healthReadRealityInfo = func() (role.RealityRuntimeInfo, bool) {
		return role.RealityRuntimeInfo{}, false
	}
	healthDefaultNodesPath = ""
	healthAllChecks = func() []health.Check {
		var checks []health.Check
		// Provide exactly 15 checks so length assertions still pass.
		for _, id := range []string{
			"service.singbox", "service.caddy", "port.udp443", "port.tcp443",
			"port.tcp80", "config.singbox", "config.caddy", "subscription.token",
			"subscription.clash", "subscription.sr", "http.subscription",
			"tls.certificate", "tls.expiry", "dns.resolve", "disk.space",
		} {
			checks = append(checks, fakeCheck{id: id, name: "fake", status: status})
		}
		return checks
	}

	return func() {
		healthResolveConfig = origResolve
		healthAllChecks = origChecks
		healthDetectComponents = origDetect
		healthReadRealityInfo = origReadReality
		healthDefaultNodesPath = origNodesPath
	}
}

func TestHealthRouting(t *testing.T) {
	restore := injectFakeRegistry(health.StatusPass)
	defer restore()

	var stdout, stderr bytes.Buffer
	code := run([]string{"health"}, &stdout, &stderr)
	if code == 2 {
		t.Errorf("health should not return usage exit code 2, got stderr: %s", stderr.String())
	}
	output := stdout.String()
	if !strings.Contains(output, "singbox-sub-manager health") {
		t.Errorf("missing header in text output:\n%s", output)
	}
	if !strings.Contains(output, "Overall: HEALTHY") {
		t.Errorf("missing Overall line in output:\n%s", output)
	}
}

func TestHealthJSON(t *testing.T) {
	restore := injectFakeRegistry(health.StatusPass)
	defer restore()

	var stdout, stderr bytes.Buffer
	code := run([]string{"health", "--json"}, &stdout, &stderr)
	if code == 2 {
		t.Errorf("health --json should not return usage exit code 2")
	}

	var parsed struct {
		Status  string `json:"status"`
		Summary struct {
			Passed   int `json:"passed"`
			Warnings int `json:"warnings"`
			Failed   int `json:"failed"`
		} `json:"summary"`
		Checks []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("failed to parse JSON output: %v\nraw: %s", err, stdout.String())
	}
	if parsed.Status == "" {
		t.Error("JSON status field is empty")
	}
	if len(parsed.Checks) != 15 {
		t.Errorf("expected 15 checks in JSON, got %d", len(parsed.Checks))
	}
}

func TestHealthVerbose(t *testing.T) {
	restore := injectFakeRegistry(health.StatusPass)
	defer restore()

	var stdout, stderr bytes.Buffer
	code := run([]string{"health", "--verbose"}, &stdout, &stderr)
	if code == 2 {
		t.Errorf("health --verbose should not return usage exit code 2")
	}
	if !strings.Contains(stdout.String(), "ms)") {
		t.Errorf("verbose output should contain timing, got:\n%s", stdout.String())
	}
}

func TestHealthDomainFlag(t *testing.T) {
	restore := injectFakeRegistry(health.StatusPass)
	defer restore()

	var stdout, stderr bytes.Buffer
	code := run([]string{"health", "--domain", "test.example.com"}, &stdout, &stderr)
	if code == 2 {
		t.Errorf("health --domain should not return usage exit code 2")
	}
}

func TestHealthUnknownFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"health", "--unknown-flag"}, &stdout, &stderr)
	if code != 3 {
		t.Errorf("expected exit code 3 for unknown flag, got %d", code)
	}
}

func TestHealthExtraArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"health", "extra-arg"}, &stdout, &stderr)
	if code != 3 {
		t.Errorf("expected exit code 3 for extra arguments, got %d", code)
	}
}

func TestHealthUsageIncluded(t *testing.T) {
	var stdout, stderr bytes.Buffer
	run([]string{}, &stdout, &stderr)
	if !strings.Contains(stderr.String(), "health") {
		t.Errorf("usage output should mention health command:\n%s", stderr.String())
	}
}

func TestUsageDocumentsRemoteHealthFlags(t *testing.T) {
	var stderr bytes.Buffer
	run([]string{}, &bytes.Buffer{}, &stderr)
	if !strings.Contains(stderr.String(), "health   [--json] [--verbose] [--domain DOMAIN] [--remote --nodes PATH]") {
		t.Fatalf("usage should document explicit remote health invocation: %s", stderr.String())
	}
}

func TestHealthNoSecretInOutput(t *testing.T) {
	restore := injectFakeRegistry(health.StatusPass)
	defer restore()

	var stdout, stderr bytes.Buffer
	run([]string{"health", "--json"}, &stdout, &stderr)
	combined := stdout.String() + stderr.String()
	for _, secret := range []string{"password", "obfs_password"} {
		if strings.Contains(strings.ToLower(combined), secret) {
			t.Errorf("output contains potential secret %q", secret)
		}
	}
}

func TestHealth_RemoteFlagError(t *testing.T) {
	oldResolve := healthResolveConfig
	oldChecks := healthAllChecks
	defer func() {
		healthResolveConfig = oldResolve
		healthAllChecks = oldChecks
	}()

	healthResolveConfig = func(domain string, readFile func(string) ([]byte, error)) health.Config {
		return health.Config{
			Timeouts: health.DefaultTimeouts(),
		}
	}
	healthAllChecks = func() []health.Check { return nil }

	tmpDir := t.TempDir()
	badNodesPath := tmpDir + "/bad-nodes.conf"
	os.WriteFile(badNodesPath, []byte("[bad]\nSERVER=1\nPORT=abc\nPASSWORD=p\nOBFS_PASSWORD=o\nSNI=s"), 0644)

	var stdout, stderr bytes.Buffer
	exitCode := cmdHealth([]string{"--remote", "--nodes", badNodesPath}, &stdout, &stderr)
	if exitCode != 3 {
		t.Errorf("expected exit code 3, got %d", exitCode)
	}
	if !strings.Contains(stderr.String(), "error: failed to load remote nodes") {
		t.Errorf("expected error about remote nodes, got %s", stderr.String())
	}
}

func TestHealth_RemoteProbeRuntimeMissingDegradesToWarn(t *testing.T) {
	oldResolve := healthResolveConfig
	oldChecks := healthAllChecks
	oldDetect := healthDetectComponents
	oldSingbox := healthResolveSingbox
	defer func() {
		healthResolveConfig = oldResolve
		healthAllChecks = oldChecks
		healthDetectComponents = oldDetect
		healthResolveSingbox = oldSingbox
	}()

	healthResolveConfig = func(domain string, _ func(string) ([]byte, error)) health.Config {
		return health.Config{Domain: domain, Timeouts: health.DefaultTimeouts()}
	}
	healthDetectComponents = func() role.HostComponents {
		return role.HostComponents{
			Center:  role.Result{Status: role.StatusYes},
			Reality: realitynode.DetectResult{Status: realitynode.StatusNotInstalled},
		}
	}
	healthAllChecks = func() []health.Check {
		return []health.Check{fakeCheck{id: "service.caddy", name: "caddy", status: health.StatusPass}}
	}
	healthResolveSingbox = func() (string, error) {
		return "", role.ErrSingboxRuntimeNotFound
	}

	tmpDir := t.TempDir()
	nodesFile := tmpDir + "/nodes.conf"
	if err := os.WriteFile(nodesFile, []byte("# schema-version: 2\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := cmdHealth([]string{"--json", "--remote", "--nodes", nodesFile}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (degraded), stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	var report struct {
		Status string          `json:"status"`
		Checks []health.Result `json:"checks"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	found := false
	for _, c := range report.Checks {
		if c.ID == "remote.runtime" && c.Status == health.StatusWarn && c.Code == health.CodeRemoteProbeRuntimeMissing {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected remote.runtime warn with code %q in %+v", health.CodeRemoteProbeRuntimeMissing, report.Checks)
	}
}

func TestHealth_ComponentWiring(t *testing.T) {
	restore := func() func() {
		oldResolve := healthResolveConfig
		oldChecks := healthAllChecks
		oldDetect := healthDetectComponents
		oldReadReality := healthReadRealityInfo
		oldReadHy2 := healthReadHy2Info
		oldNodesPath := healthDefaultNodesPath
		healthAllChecks = nil
		return func() {
			healthResolveConfig = oldResolve
			healthAllChecks = oldChecks
			healthDetectComponents = oldDetect
			healthReadRealityInfo = oldReadReality
			healthReadHy2Info = oldReadHy2
			healthDefaultNodesPath = oldNodesPath
		}
	}

	parseReport := func(t *testing.T, data []byte) map[string]health.Result {
		t.Helper()
		var rep struct {
			Checks []health.Result `json:"checks"`
		}
		if err := json.Unmarshal(data, &rep); err != nil {
			t.Fatalf("unmarshal report: %v\nraw: %s", err, string(data))
		}
		m := make(map[string]health.Result, len(rep.Checks))
		for _, c := range rep.Checks {
			m[c.ID] = c
		}
		return m
	}

	t.Run("StatusUncertain emits role.center FAIL and exits 1", func(t *testing.T) {
		defer restore()()
		healthDetectComponents = func() role.HostComponents {
			return role.HostComponents{
				Center:  role.Result{Status: role.StatusUncertain, Reasons: []string{"install.json unparseable"}},
				Reality: realitynode.DetectResult{Status: realitynode.StatusNotInstalled},
			}
		}
		healthResolveConfig = func(domain string, _ func(string) ([]byte, error)) health.Config {
			return health.Config{
				Domain:   "sub.example.test",
				Timeouts: health.DefaultTimeouts(),
				Runner:   fakeHealthRunner{},
				DiskFree: func(string) (uint64, error) { return 10 << 30, nil },
			}
		}
		var stdout, stderr bytes.Buffer
		code := cmdHealth([]string{"--json"}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		checks := parseReport(t, stdout.Bytes())
		rc, ok := checks["role.center"]
		if !ok || rc.Status != health.StatusFail || !strings.Contains(rc.Message, "install.json unparseable") {
			t.Fatalf("role.center = %+v (ok=%v), want FAIL with reason", rc, ok)
		}
		if _, hasSingbox := checks["service.singbox"]; hasSingbox {
			t.Errorf("pure center must not include service.singbox")
		}
	})

	t.Run("pure node host skips center checks and includes reality and disk.space", func(t *testing.T) {
		defer restore()()
		healthDetectComponents = func() role.HostComponents {
			return role.HostComponents{
				Center:  role.Result{Status: role.StatusNo},
				Reality: realitynode.DetectResult{Status: realitynode.StatusInstalled},
			}
		}
		healthReadRealityInfo = func() (role.RealityRuntimeInfo, bool) {
			return role.RealityRuntimeInfo{
				ListenPort: 8443,
				ConfigPath: "/etc/proxyctl-reality/config.json",
				SingboxBin: "/usr/local/lib/proxyctl-reality/versions/1.14.1/sing-box",
			}, true
		}
		healthResolveConfig = func(domain string, _ func(string) ([]byte, error)) health.Config {
			return health.Config{
				Timeouts: health.DefaultTimeouts(),
				Runner:   fakeHealthRunner{},
				DiskFree: func(string) (uint64, error) { return 10 << 30, nil },
			}
		}
		var stdout, stderr bytes.Buffer
		_ = cmdHealth([]string{"--json"}, &stdout, &stderr)
		checks := parseReport(t, stdout.Bytes())
		for _, want := range []string{"service.reality", "port.reality", "config.reality", "disk.space"} {
			if _, ok := checks[want]; !ok {
				t.Errorf("pure node missing check %q", want)
			}
		}
		for _, banned := range []string{"service.caddy", "https.caddy", "subscription.token"} {
			if _, ok := checks[banned]; ok {
				t.Errorf("pure node must not include %q", banned)
			}
		}
	})

	t.Run("empty center wires UninitializedSubscription so missing clash/sr return WARN with code", func(t *testing.T) {
		defer restore()()
		dir := t.TempDir()
		nodesFile := dir + "/nodes.conf"
		if err := os.WriteFile(nodesFile, []byte("# schema-version: 2\n"), 0600); err != nil {
			t.Fatal(err)
		}
		healthDefaultNodesPath = nodesFile
		healthDetectComponents = func() role.HostComponents {
			return role.HostComponents{
				Center:  role.Result{Status: role.StatusYes},
				Reality: realitynode.DetectResult{Status: realitynode.StatusNotInstalled},
			}
		}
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
		_ = cmdHealth([]string{"--json"}, &stdout, &stderr)
		checks := parseReport(t, stdout.Bytes())
		for _, id := range []string{"subscription.clash", "subscription.sr"} {
			res := checks[id]
			if res.Status != health.StatusWarn || res.Code != health.CodeUninitializedSubscription {
				t.Errorf("%s = %+v, want WARN + %q", id, res, health.CodeUninitializedSubscription)
			}
		}
		if _, ok := checks["https.caddy"]; !ok {
			t.Errorf("expected https.caddy check in pure center report")
		}
	})

	t.Run("health --json --remote with corrupt nodes.conf still outputs 3 subscription FAILs", func(t *testing.T) {
		defer restore()()
		dir := t.TempDir()
		nodesFile := filepath.Join(dir, "nodes.conf")
		if err := os.WriteFile(nodesFile, []byte("not-a-valid-node-line\n"), 0600); err != nil {
			t.Fatal(err)
		}
		healthDefaultNodesPath = nodesFile
		healthDetectComponents = func() role.HostComponents {
			return role.HostComponents{
				Center:  role.Result{Status: role.StatusYes},
				Reality: realitynode.DetectResult{Status: realitynode.StatusNotInstalled},
			}
		}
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
		code := cmdHealth([]string{"--json", "--remote", "--nodes", nodesFile}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit = %d, want 1 (unhealthy); stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		checks := parseReport(t, stdout.Bytes())
		for _, id := range []string{"subscription.clash", "subscription.sr", "http.subscription"} {
			if checks[id].Status != health.StatusFail {
				t.Errorf("%s = %+v, want FAIL", id, checks[id])
			}
		}
	})

	t.Run("non-center host checks root filesystem instead of /var/www/proxy-sub", func(t *testing.T) {
		defer restore()()
		var statPath string
		healthDetectComponents = func() role.HostComponents {
			return role.HostComponents{
				Center:  role.Result{Status: role.StatusNo},
				Reality: realitynode.DetectResult{Status: realitynode.StatusNotInstalled},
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
		code := cmdHealth([]string{"--json"}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("exit = %d, want 0; stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		if statPath != "/" {
			t.Errorf("disk.space checked %q on non-center host, want \"/\"", statPath)
		}
	})

	t.Run("dual-protocol cohost wires Reality and Hy2 info and handles read failures", func(t *testing.T) {
		defer restore()()
		dir := t.TempDir()
		nodesFile := filepath.Join(dir, "nodes.conf")
		if err := os.WriteFile(nodesFile, []byte("# schema-version: 2\n"), 0600); err != nil {
			t.Fatal(err)
		}
		healthDefaultNodesPath = nodesFile
		healthDetectComponents = func() role.HostComponents {
			return role.HostComponents{
				Center:  role.Result{Status: role.StatusYes},
				Reality: realitynode.DetectResult{Status: realitynode.StatusInstalled},
				Hy2:     hy2node.DetectResult{Status: hy2node.StatusInstalled},
			}
		}
		healthReadRealityInfo = func() (role.RealityRuntimeInfo, bool) {
			return role.RealityRuntimeInfo{
				ListenPort: 8443,
				ConfigPath: "/etc/proxyctl-reality/config.json",
				SingboxBin: "/usr/local/lib/proxyctl-reality/versions/1.14.1/sing-box",
			}, true
		}
		healthReadHy2Info = func() (role.Hy2RuntimeInfo, bool) {
			return role.Hy2RuntimeInfo{
				ListenPort: 8444,
				ConfigPath: "/etc/proxyctl-hy2/config.json",
				SingboxBin: "/usr/local/lib/proxyctl-hy2/versions/1.14.1/sing-box",
			}, true
		}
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
		_ = cmdHealth([]string{"--json"}, &stdout, &stderr)
		checks := parseReport(t, stdout.Bytes())
		for _, want := range []string{"service.reality", "port.reality", "config.reality", "service.hy2", "port.hy2", "config.hy2"} {
			if _, ok := checks[want]; !ok {
				t.Errorf("dual-protocol cohost missing check %q", want)
			}
		}

		// When runtime info readers return false, checks still run without panic and report failure cleanly.
		healthReadRealityInfo = func() (role.RealityRuntimeInfo, bool) { return role.RealityRuntimeInfo{}, false }
		healthReadHy2Info = func() (role.Hy2RuntimeInfo, bool) { return role.Hy2RuntimeInfo{}, false }
		stdout.Reset()
		stderr.Reset()
		code := cmdHealth([]string{"--json"}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit = %d, want 1 when runtime info unavailable", code)
		}
		checks = parseReport(t, stdout.Bytes())
		if checks["port.reality"].Status != health.StatusFail || checks["port.hy2"].Status != health.StatusFail {
			t.Errorf("expected port.reality and port.hy2 FAIL when runtime info missing, got reality=%+v hy2=%+v", checks["port.reality"], checks["port.hy2"])
		}
	})
}

type fakeHealthRunner struct{}

func (fakeHealthRunner) Run(_ context.Context, name string, args ...string) health.CommandResult {
	if name == "systemctl" && len(args) >= 2 && args[0] == "is-active" {
		return health.CommandResult{Stdout: "active\n", ExitCode: 0}
	}
	return health.CommandResult{ExitCode: 0}
}

type captureConfigCheck struct {
	called   *bool
	captured *health.Config
}

func (c captureConfigCheck) ID() string   { return "test.capture" }
func (c captureConfigCheck) Name() string { return "capture config" }
func (c captureConfigCheck) Run(_ context.Context, cfg health.Config) health.Result {
	*c.called = true
	*c.captured = cfg
	return health.Result{
		ID:      c.ID(),
		Name:    c.Name(),
		Status:  health.StatusPass,
		Message: "captured",
	}
}

func TestCmdHealthDualProtocolRuntimeConfigInjection(t *testing.T) {
	realityInfo := role.RealityRuntimeInfo{
		ListenPort: 18443,
		ConfigPath: "/etc/proxyctl-reality/custom-reality.json",
		SingboxBin: "/usr/local/lib/proxyctl-reality/versions/1.14.1/sing-box-reality",
	}
	hy2Info := role.Hy2RuntimeInfo{
		ListenPort: 28444,
		ConfigPath: "/etc/proxyctl-hy2/custom-hy2.json",
		SingboxBin: "/usr/local/lib/proxyctl-hy2/versions/1.14.2/sing-box-hy2",
	}

	cases := []struct {
		name           string
		realityOK      bool
		hy2OK          bool
		wantReality    role.RealityRuntimeInfo
		wantHy2        role.Hy2RuntimeInfo
		realityPayload role.RealityRuntimeInfo
		hy2Payload     role.Hy2RuntimeInfo
	}{
		{
			name:           "both reality and hy2 succeed",
			realityOK:      true,
			hy2OK:          true,
			realityPayload: realityInfo,
			hy2Payload:     hy2Info,
			wantReality:    realityInfo,
			wantHy2:        hy2Info,
		},
		{
			name:           "reality read fails while hy2 succeeds",
			realityOK:      false,
			hy2OK:          true,
			realityPayload: realityInfo,
			hy2Payload:     hy2Info,
			wantReality:    role.RealityRuntimeInfo{},
			wantHy2:        hy2Info,
		},
		{
			name:           "hy2 read fails while reality succeeds",
			realityOK:      true,
			hy2OK:          false,
			realityPayload: realityInfo,
			hy2Payload:     hy2Info,
			wantReality:    realityInfo,
			wantHy2:        role.Hy2RuntimeInfo{},
		},
		{
			name:           "both reality and hy2 reads fail",
			realityOK:      false,
			hy2OK:          false,
			realityPayload: realityInfo,
			hy2Payload:     hy2Info,
			wantReality:    role.RealityRuntimeInfo{},
			wantHy2:        role.Hy2RuntimeInfo{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			origResolve := healthResolveConfig
			origChecks := healthAllChecks
			origDetect := healthDetectComponents
			origReadReality := healthReadRealityInfo
			origReadHy2 := healthReadHy2Info
			origNodesPath := healthDefaultNodesPath
			defer func() {
				healthResolveConfig = origResolve
				healthAllChecks = origChecks
				healthDetectComponents = origDetect
				healthReadRealityInfo = origReadReality
				healthReadHy2Info = origReadHy2
				healthDefaultNodesPath = origNodesPath
			}()

			var called bool
			var got health.Config

			healthResolveConfig = func(domain string, _ func(string) ([]byte, error)) health.Config {
				return health.Config{
					Domain:   domain,
					Timeouts: health.DefaultTimeouts(),
				}
			}
			healthDetectComponents = func() role.HostComponents {
				return role.HostComponents{
					Center:  role.Result{Status: role.StatusYes},
					Reality: realitynode.DetectResult{Status: realitynode.StatusInstalled},
					Hy2:     hy2node.DetectResult{Status: hy2node.StatusInstalled},
				}
			}
			healthReadRealityInfo = func() (role.RealityRuntimeInfo, bool) {
				return tc.realityPayload, tc.realityOK
			}
			healthReadHy2Info = func() (role.Hy2RuntimeInfo, bool) {
				return tc.hy2Payload, tc.hy2OK
			}
			healthAllChecks = func() []health.Check {
				return []health.Check{captureConfigCheck{called: &called, captured: &got}}
			}

			var stdout, stderr bytes.Buffer
			code := cmdHealth([]string{"--json"}, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("cmdHealth exit = %d, want 0; stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
			if !called {
				t.Fatalf("captureConfigCheck was not executed")
			}

			if got.RealityPort != tc.wantReality.ListenPort {
				t.Errorf("cfg.RealityPort = %d, want %d", got.RealityPort, tc.wantReality.ListenPort)
			}
			if got.RealityConfig != tc.wantReality.ConfigPath {
				t.Errorf("cfg.RealityConfig = %q, want %q", got.RealityConfig, tc.wantReality.ConfigPath)
			}
			if got.RealitySingboxBin != tc.wantReality.SingboxBin {
				t.Errorf("cfg.RealitySingboxBin = %q, want %q", got.RealitySingboxBin, tc.wantReality.SingboxBin)
			}
			if got.Hy2Port != tc.wantHy2.ListenPort {
				t.Errorf("cfg.Hy2Port = %d, want %d", got.Hy2Port, tc.wantHy2.ListenPort)
			}
			if got.Hy2Config != tc.wantHy2.ConfigPath {
				t.Errorf("cfg.Hy2Config = %q, want %q", got.Hy2Config, tc.wantHy2.ConfigPath)
			}
			if got.Hy2SingboxBin != tc.wantHy2.SingboxBin {
				t.Errorf("cfg.Hy2SingboxBin = %q, want %q", got.Hy2SingboxBin, tc.wantHy2.SingboxBin)
			}
		})
	}
}
