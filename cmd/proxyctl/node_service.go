package main

// node_service.go implements design spec §8's `proxyctl node service
// install|reinstall|show` (Task 7) and `uninstall [--purge [--export-backup
// PATH]]` / `recover [--abandon]` (Task 8). All of them are unconditionally
// strict mode (§4.5); parsing always completes, in full, before any root
// check, lock, network call or write (§4.5's "执行任何修改、网络请求或加锁
// 之前，先完整解析全部argv" and G2). Role detection (internal/role) and
// lock orchestration (internal/hostlock) live here, at the CLI layer —
// internal/realitynode's Install/Reinstall/Show never import either
// package, so the layering stays one-directional (CLI orchestrates role +
// lock + realitynode; realitynode never reaches back for them).
import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/hostlock"
	"github.com/hlpclg/singbox-sub-manager/internal/hy2node"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/role"
)

// showLockWait is spec §8's "show只取L3/L4,最长等待10秒".
const showLockWait = 10 * time.Second

func nodeServiceUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: proxyctl node service <install|reinstall|show|uninstall|recover> [args]")
	fmt.Fprintln(w, "  install   [--type vless-reality|hysteria2] --name NAME --server ADDR [--port PORT] [--sni SNI]")
	fmt.Fprintln(w, "  reinstall [--type vless-reality|hysteria2] [--singbox-version V --singbox-sha256 H]")
	fmt.Fprintln(w, "  show      [--type vless-reality|hysteria2]")
	fmt.Fprintln(w, "  uninstall [--type vless-reality|hysteria2] [--purge [--export-backup PATH]]")
	fmt.Fprintln(w, "  recover   [--type vless-reality|hysteria2] [--abandon]")
}

func parseServiceType(parsed StrictArgs) (string, error) {
	if !parsed.Set["type"] {
		return "vless-reality", nil
	}
	switch parsed.Values["type"] {
	case "vless-reality", "hysteria2":
		return parsed.Values["type"], nil
	default:
		return "", fmt.Errorf("unknown --type %q (want vless-reality or hysteria2)", parsed.Values["type"])
	}
}

func cmdNodeService(args []string, stdout, stderr io.Writer) int {
	if IsHelpOnly(args) {
		nodeServiceUsage(stdout)
		return 0
	}
	if len(args) < 1 {
		nodeServiceUsage(stderr)
		return 2
	}
	switch args[0] {
	case "install":
		return cmdNodeServiceInstall(args[1:], stdout, stderr)
	case "reinstall":
		return cmdNodeServiceReinstall(args[1:], stdout, stderr)
	case "show":
		return cmdNodeServiceShow(args[1:], stdout, stderr)
	case "uninstall":
		return cmdNodeServiceUninstall(args[1:], stdout, stderr)
	case "recover":
		return cmdNodeServiceRecover(args[1:], stdout, stderr)
	default:
		nodeServiceUsage(stderr)
		return 2
	}
}

// --- shared plumbing ---

// serviceRuntime is every process-level dependency the node service
// commands touch besides realitynode's own Env: the effective uid, subscription
// center role detection, host lock acquisition, construction of the
// realitynode.Env (which is where network, systemd and the filesystem come
// from) and the signal-cancelled context. Production wires the real ones;
// tests replace newServiceRuntime wholesale so they need neither root, nor
// /run/lock, nor a real host (spec §14.1/§14.3).
type serviceRuntime struct {
	geteuid      func() int
	detectRole   func() role.Result
	acquire      func(ctx context.Context, levels ...hostlock.Level) (*hostlock.Lease, error)
	newEnv       func() *realitynode.Env
	newHy2Env    func() *hy2node.Env
	newContext   func() (context.Context, context.CancelFunc)
	runInstall   func(ctx context.Context, env *realitynode.Env, plan realitynode.InstallPlan) realitynode.Result
	runReinstall func(ctx context.Context, env *realitynode.Env, plan realitynode.ReinstallPlan) realitynode.Result
}

var newServiceRuntime = productionServiceRuntime

func productionServiceRuntime() serviceRuntime {
	return serviceRuntime{
		geteuid: os.Geteuid,
		detectRole: func() role.Result {
			return role.DetectSubscriptionCenter(role.OSFS(), role.ProdPaths())
		},
		acquire: func(ctx context.Context, levels ...hostlock.Level) (*hostlock.Lease, error) {
			return hostlock.Acquire(ctx, hostlock.ProdPaths(), hostlock.AcquireOptions{}, levels...)
		},
		newEnv:     productionServiceEnv,
		newHy2Env:  productionHy2Env,
		newContext: installBaseContext,
	}
}

func productionHy2Env() *hy2node.Env {
	runner := realitynode.ExecRunner{}
	return &hy2node.Env{
		Roots:           hy2node.ProdRoots(),
		FS:              hy2node.OSStateFS(),
		TrustedOwnerUID: 0,
		TrustedOwnerGID: 0,
		GOARCH:          runtime.GOARCH,
		ProxyctlVersion: Version,
		Systemd:         realitynode.Systemctl{Runner: runner},
	}
}

func (rt serviceRuntime) hy2Env() *hy2node.Env {
	if rt.newHy2Env != nil {
		return rt.newHy2Env()
	}
	return productionHy2Env()
}

func reportHy2Result(r hy2node.Result, stdout, stderr io.Writer) int {
	if r.Stdout != "" {
		fmt.Fprint(stdout, r.Stdout)
	}
	if r.Stderr != "" {
		fmt.Fprint(stderr, r.Stderr)
	}
	return r.ExitCode
}

// installBaseContext wires SIGINT/SIGTERM cancellation (spec §13.3:
// "收到SIGINT或SIGTERM时,取消主context") into the context every node
// service command passes straight through to realitynode.
func installBaseContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sigCh:
			cancel()
		case <-ctx.Done():
		}
		signal.Stop(sigCh)
	}()
	return ctx, cancel
}

// requireRoot implements spec §8's "检查root" step.
func (rt serviceRuntime) requireRoot(stderr io.Writer) bool {
	if rt.geteuid() != 0 {
		fmt.Fprintln(stderr, "error: this command must be run as root (sudo)")
		return false
	}
	return true
}

// requireKnownRole implements spec §4.2 item 1's role check: StatusUncertain
// is refused; StatusYes and StatusNo are both allowed (port 80/443 exclusion
// applies when StatusYes). The role line goes to stderr only.
func (rt serviceRuntime) requireKnownRole(stderr io.Writer) (role.Status, bool) {
	result := rt.detectRole()
	fmt.Fprintf(stderr, "subscription center role: %s\n", roleStatusString(result))
	if result.Status == role.StatusUncertain {
		fmt.Fprintln(stderr, "error: this host's subscription-center role is uncertain; resolve the inconsistency before managing a local node service")
		return result.Status, false
	}
	return result.Status, true
}

func checkCohostRealityPort(roleStatus role.Status, port int, stderr io.Writer) bool {
	if roleStatus == role.StatusYes && (port == 80 || port == 443) {
		fmt.Fprintf(stderr, "error: port %d is reserved by the local subscription center (TCP 80/443); choose a different port (for example --port 8443)\n", port)
		return false
	}
	return true
}

func checkCohostExistingRealityPort(roleStatus role.Status, env *realitynode.Env, stderr io.Writer) bool {
	if roleStatus != role.StatusYes {
		return true
	}
	port, err := readTrustedRealityListenPort(env.Roots, env.FS)
	if err != nil {
		fmt.Fprintf(stderr, "error: cannot verify Reality instance listen_port on this subscription center (%v); refusing to reinstall\n", err)
		return false
	}
	if port == 80 || port == 443 {
		fmt.Fprintf(stderr, "error: existing Reality instance uses port %d, which conflicts with the local subscription center (TCP 80/443); run `proxyctl node service uninstall --purge` and install with a non-80/443 port (for example --port 8443)\n", port)
		return false
	}
	return true
}

func roleStatusString(r role.Result) string {
	switch r.Status {
	case role.StatusYes:
		return "yes"
	case role.StatusNo:
		return "no"
	default:
		if len(r.Reasons) > 0 {
			return "uncertain (" + strings.Join(r.Reasons, "; ") + ")"
		}
		return "uncertain"
	}
}

// productionServiceEnv builds the real *realitynode.Env for node service
// commands: every dependency realitynode.Env declares defaults to the
// real implementation when left zero-valued (documented on each field in
// service.go), so only what actually needs a concrete production value is
// set here.
func productionServiceEnv() *realitynode.Env {
	runner := realitynode.ExecRunner{}
	return &realitynode.Env{
		Roots:            realitynode.ProdRoots(),
		FS:               realitynode.OSStateFS(),
		TrustedOwnerUID:  0,
		TrustedOwnerGID:  0,
		GOOS:             "linux",
		GOARCH:           runtime.GOARCH,
		SystemdAvailable: systemdAvailable,
		OSRelease:        readOSRelease,
		UFWActive:        ufwActive,
		Downloader:       realitynode.HTTPDownloader{},
		Runner:           runner,
		Systemd:          realitynode.Systemctl{Runner: runner},
		ProxyctlVersion:  Version,
	}
}

// systemdAvailable/readOSRelease/ufwActive are tiny seams kept as plain
// functions (not struct fields) since production node.go has exactly one
// call site for each; realitynode.Env's own fields are what test code
// injects instead.
func systemdAvailable() bool {
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

func readOSRelease() (id, versionID string, err error) {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "", "", err
	}
	i, v := realitynode.ParseOSRelease(string(data))
	return i, v, nil
}

func ufwActive() (bool, error) {
	out, err := exec.Command("ufw", "status").CombinedOutput()
	if err != nil {
		// ufw not installed, or not permitted to query it: spec §8.1 only
		// wants a best-effort warning, never a hard failure.
		return false, err
	}
	return strings.Contains(string(out), "Status: active"), nil
}

// reportServiceResult maps a realitynode.Result to this command's exit
// code and stdout/stderr output (spec §13.1's table), without ever
// pattern-matching an error string:
//
//	PreTransaction                       -> 1 (nothing managed was modified)
//	Err != nil (transaction had begun)   -> 5 (could not confirm recovery;
//	                                         includes tamper / gate failed /
//	                                         rollback timeout and any other
//	                                         Recover failure); the
//	                                         transaction area is named
//	Outcome rolled back                  -> 4
//	Outcome committed / plain success    -> 0
func reportServiceResult(r realitynode.Result, stdout, stderr io.Writer) int {
	for _, w := range r.Warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	code := r.ExitCode()
	switch code {
	case 1:
		if r.Err != nil {
			fmt.Fprintln(stderr, "error:", r.Err)
		}
	case 5:
		fmt.Fprintln(stderr, "error:", r.Err)
		if r.TxnDir != "" {
			fmt.Fprintf(stderr, "the transaction area %s was preserved and needs manual attention; see docs/troubleshooting.md\n", r.TxnDir)
		}
	case 4:
		if r.Cause != nil {
			fmt.Fprintln(stderr, "error:", r.Cause)
		}
		fmt.Fprintln(stderr, "the operation was automatically rolled back to its pre-transaction state")
	default:
		if r.Stdout != "" {
			fmt.Fprint(stdout, r.Stdout)
		}
		for _, n := range r.Notices {
			fmt.Fprintln(stderr, n)
		}
	}
	return code
}

// --- install ---

func cmdNodeServiceInstall(args []string, stdout, stderr io.Writer) int {
	rt := newServiceRuntime()
	if IsHelpOnly(args) {
		fmt.Fprintln(stdout, "usage: proxyctl node service install [--type vless-reality|hysteria2] --name NAME --server ADDR [--port PORT] [--sni SNI]")
		return 0
	}
	specs := []FlagSpec{
		{Name: "type", Kind: FlagString},
		{Name: "name", Kind: FlagString},
		{Name: "server", Kind: FlagString},
		{Name: "port", Kind: FlagString},
		{Name: "sni", Kind: FlagString},
		{Name: "abandon", Kind: FlagBool}, // recognised only to reject it with CheckAbandonPlacement's message
	}
	parsed, err := StrictScan(args, specs, 0)
	if err == nil {
		err = CheckAbandonPlacement(parsed, false)
	}
	svcType := "vless-reality"
	if err == nil {
		svcType, err = parseServiceType(parsed)
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	name := parsed.Values["name"]
	server := parsed.Values["server"]
	sni := parsed.Values["sni"]
	if sni == "" {
		if svcType == "hysteria2" {
			sni = hy2node.DefaultSNI
		} else {
			sni = realitynode.DefaultSNI
		}
	}
	port := realitynode.DefaultPort
	if svcType == "hysteria2" {
		port = hy2node.DefaultPort
	}
	if v, ok := parsed.Values["port"]; ok {
		p, perr := strconv.Atoi(v)
		if perr != nil {
			fmt.Fprintln(stderr, "error: --port must be an integer")
			return 2
		}
		port = p
	}
	if name == "" || server == "" {
		fmt.Fprintln(stderr, "error: --name and --server are required")
		return 2
	}
	if err := RejectLeadingDash(name); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}

	if svcType == "hysteria2" {
		hy2Params := hy2node.InstallParams{Name: name, Server: server, Port: port, SNI: sni}
		if err := hy2node.ValidateInstallParams(hy2Params); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 2
		}
		if !rt.requireRoot(stderr) {
			return 1
		}
		roleStatus, ok := rt.requireKnownRole(stderr)
		if !ok {
			return 1
		}
		ctx, cancel := rt.newContext()
		defer cancel()
		lease, err := rt.acquire(ctx, hostlock.L1, hostlock.L4)
		if err != nil {
			fmt.Fprintln(stderr, "error: another operation is in progress:", err)
			return 1
		}
		defer lease.Release()
		roleStatus, ok = rt.requireKnownRole(stderr)
		if !ok {
			return 1
		}
		code := reportHy2Result(hy2node.Install(ctx, rt.hy2Env(), hy2node.InstallPlan{Params: hy2Params}), stdout, stderr)
		if code == 0 && roleStatus == role.StatusYes {
			fmt.Fprintln(stderr, "hint: this host is a subscription center; you can run the command above directly on this host")
		}
		return code
	}
	// Parameter validation belongs to the parsing stage (spec §4.5, G2): a
	// bad value is a usage error (2) reported before root detection, locks
	// or any network call.
	params := realitynode.InstallParams{Name: name, Server: server, Port: port, SNI: sni}
	if err := realitynode.ValidateInstallParams(params); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}

	// Spec §8 order: parse -> root -> quick precheck (role, OS/arch/
	// systemd, instance state, disk, ports, selfcheck_port, ufw, §9.1
	// dest) -> lock (L1 then L3) -> recheck -> transaction.
	if !rt.requireRoot(stderr) {
		return 1
	}
	roleStatus, ok := rt.requireKnownRole(stderr)
	if !ok || !checkCohostRealityPort(roleStatus, port, stderr) {
		return 1
	}

	ctx, cancel := rt.newContext()
	defer cancel()

	env := rt.newEnv()
	plan, err := realitynode.PrecheckInstall(ctx, env, params)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}

	lease, err := rt.acquire(ctx, hostlock.L1, hostlock.L3)
	if err != nil {
		fmt.Fprintln(stderr, "error: another operation is in progress:", err)
		return 1
	}
	defer lease.Release()

	roleStatus, ok = rt.requireKnownRole(stderr)
	if !ok || !checkCohostRealityPort(roleStatus, port, stderr) {
		return 1
	}
	runFn := rt.runInstall
	if runFn == nil {
		runFn = realitynode.RunInstall
	}
	result := runFn(ctx, env, plan)
	code := reportServiceResult(result, stdout, stderr)
	if code == 0 && roleStatus == role.StatusYes {
		fmt.Fprintln(stderr, "hint: this host is a subscription center; you can run the command above directly on this host")
	}
	return code
}

// --- reinstall ---

func cmdNodeServiceReinstall(args []string, stdout, stderr io.Writer) int {
	rt := newServiceRuntime()
	if IsHelpOnly(args) {
		fmt.Fprintln(stdout, "usage: proxyctl node service reinstall [--type vless-reality|hysteria2] [--singbox-version V --singbox-sha256 H]")
		return 0
	}
	specs := []FlagSpec{
		{Name: "type", Kind: FlagString},
		{Name: "singbox-version", Kind: FlagString},
		{Name: "singbox-sha256", Kind: FlagString},
		{Name: "abandon", Kind: FlagBool}, // recognised only to reject it with CheckAbandonPlacement's message
		// name/server/port/sni are deliberately not listed: under strict
		// mode they are unknown flags (spec §8.2), exit 2.
	}
	parsed, err := StrictScan(args, specs, 0)
	if err == nil {
		err = CheckAbandonPlacement(parsed, false)
	}
	svcType := "vless-reality"
	if err == nil {
		svcType, err = parseServiceType(parsed)
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	// spec §6: "缺少任一个都是退出码2" — a usage error, checked at the CLI
	// layer (not left to realitynode.Reinstall's own defensive re-check,
	// whose failure is a precondition/state error and maps to exit 1).
	if (parsed.Values["singbox-version"] == "") != (parsed.Values["singbox-sha256"] == "") {
		fmt.Fprintln(stderr, "error: --singbox-version and --singbox-sha256 must both be given, or both omitted")
		return 2
	}

	if !rt.requireRoot(stderr) {
		return 1
	}
	roleStatus, ok := rt.requireKnownRole(stderr)
	if !ok {
		return 1
	}

	ctx, cancel := rt.newContext()
	defer cancel()

	if svcType == "hysteria2" {
		lease, err := rt.acquire(ctx, hostlock.L1, hostlock.L4)
		if err != nil {
			fmt.Fprintln(stderr, "error: another operation is in progress:", err)
			return 1
		}
		defer lease.Release()
		roleStatus, ok = rt.requireKnownRole(stderr)
		if !ok {
			return 1
		}
		code := reportHy2Result(hy2node.Reinstall(ctx, rt.hy2Env(), hy2node.ReinstallPlan{
			SingboxVersion: parsed.Values["singbox-version"],
			SingboxSHA256:  parsed.Values["singbox-sha256"],
		}), stdout, stderr)
		if code == 0 && roleStatus == role.StatusYes {
			fmt.Fprintln(stderr, "hint: this host is a subscription center; you can run the command above directly on this host")
		}
		return code
	}

	env := rt.newEnv()
	plan, err := realitynode.PrecheckReinstall(ctx, env, realitynode.ReinstallParams{
		SingboxVersion: parsed.Values["singbox-version"],
		SingboxSHA256:  parsed.Values["singbox-sha256"],
	})
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if !checkCohostExistingRealityPort(roleStatus, env, stderr) {
		return 1
	}

	lease, err := rt.acquire(ctx, hostlock.L1, hostlock.L3)
	if err != nil {
		fmt.Fprintln(stderr, "error: another operation is in progress:", err)
		return 1
	}
	defer lease.Release()

	roleStatus, ok = rt.requireKnownRole(stderr)
	if !ok || !checkCohostExistingRealityPort(roleStatus, env, stderr) {
		return 1
	}
	runFn := rt.runReinstall
	if runFn == nil {
		runFn = realitynode.RunReinstall
	}
	result := runFn(ctx, env, plan)
	code := reportServiceResult(result, stdout, stderr)
	if code == 0 && roleStatus == role.StatusYes {
		fmt.Fprintln(stderr, "hint: this host is a subscription center; you can run the command above directly on this host")
	}
	return code
}

// --- show ---

func cmdNodeServiceShow(args []string, stdout, stderr io.Writer) int {
	rt := newServiceRuntime()
	if IsHelpOnly(args) {
		fmt.Fprintln(stdout, "usage: proxyctl node service show [--type vless-reality|hysteria2]")
		return 0
	}
	showParsed, err := StrictScan(args, []FlagSpec{
		{Name: "type", Kind: FlagString},
		{Name: "abandon", Kind: FlagBool},
	}, 0)
	if err == nil {
		err = CheckAbandonPlacement(showParsed, false)
	}
	svcType := "vless-reality"
	if err == nil {
		svcType, err = parseServiceType(showParsed)
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if !rt.requireRoot(stderr) {
		return 1
	}

	base, cancelBase := rt.newContext()
	defer cancelBase()
	ctx, cancel := context.WithTimeout(base, showLockWait)
	defer cancel()
	if svcType == "hysteria2" {
		lease, err := rt.acquire(ctx, hostlock.L4)
		if err != nil {
			fmt.Fprintln(stderr, "error: another operation is in progress:", err)
			return 1
		}
		defer lease.Release()
		return reportHy2Result(hy2node.Show(context.Background(), rt.hy2Env()), stdout, stderr)
	}
	lease, err := rt.acquire(ctx, hostlock.L3)
	if err != nil {
		fmt.Fprintln(stderr, "error: another operation is in progress:", err)
		return 1
	}
	defer lease.Release()

	env := rt.newEnv()
	result := realitynode.Show(context.Background(), env)
	return reportServiceResult(result, stdout, stderr)
}

// --- uninstall (spec §8.4, §8.5) ---

func cmdNodeServiceUninstall(args []string, stdout, stderr io.Writer) int {
	rt := newServiceRuntime()
	if IsHelpOnly(args) {
		fmt.Fprintln(stdout, "usage: proxyctl node service uninstall [--type vless-reality|hysteria2] [--purge [--export-backup PATH]]")
		return 0
	}
	specs := []FlagSpec{
		{Name: "type", Kind: FlagString},
		{Name: "purge", Kind: FlagBool},
		{Name: "export-backup", Kind: FlagString},
		{Name: "abandon", Kind: FlagBool}, // recognised only to reject it with CheckAbandonPlacement's message
	}
	parsed, err := StrictScan(args, specs, 0)
	if err == nil {
		err = CheckAbandonPlacement(parsed, false)
	}
	svcType := "vless-reality"
	if err == nil {
		svcType, err = parseServiceType(parsed)
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	purge := parsed.Bool("purge")
	exportPath := ""
	if parsed.Set["export-backup"] {
		exportPath = parsed.Values["export-backup"]
		if !purge {
			fmt.Fprintln(stderr, "error: --export-backup is only valid together with --purge")
			return 2
		}
		if exportPath == "" {
			fmt.Fprintln(stderr, "error: --export-backup needs a non-empty path")
			return 2
		}
		// A relative path is resolved against the working directory here, at
		// parse time; the value itself is only a string, nothing is touched.
		abs, aerr := filepath.Abs(exportPath)
		if aerr != nil {
			fmt.Fprintln(stderr, "error: --export-backup:", aerr)
			return 2
		}
		exportPath = abs
	}
	params := realitynode.UninstallParams{Purge: purge, ExportPath: exportPath}

	// Spec §8 order: parse -> root -> quick precheck -> lock (L1 then L3/L4) ->
	// recheck -> transaction. uninstall/purge recheck only the instance state
	// (§8's table), so — unlike install/reinstall — no role detection.
	if !rt.requireRoot(stderr) {
		return 1
	}
	ctx, cancel := rt.newContext()
	defer cancel()

	if svcType == "hysteria2" {
		lease, err := rt.acquire(ctx, hostlock.L1, hostlock.L4)
		if err != nil {
			fmt.Fprintln(stderr, "error: another operation is in progress:", err)
			return 1
		}
		defer lease.Release()
		return reportHy2Result(hy2node.Uninstall(ctx, rt.hy2Env(), hy2node.UninstallPlan{Purge: purge, ExportBackup: exportPath}), stdout, stderr)
	}

	env := rt.newEnv()
	plan, err := realitynode.PrecheckUninstall(ctx, env, params)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	lease, err := rt.acquire(ctx, hostlock.L1, hostlock.L3)
	if err != nil {
		fmt.Fprintln(stderr, "error: another operation is in progress:", err)
		return 1
	}
	defer lease.Release()

	result := realitynode.RunUninstall(ctx, env, plan)
	return reportServiceResult(result, stdout, stderr)
}

// --- recover (spec §8.6) ---

func cmdNodeServiceRecover(args []string, stdout, stderr io.Writer) int {
	rt := newServiceRuntime()
	if IsHelpOnly(args) {
		fmt.Fprintln(stdout, "usage: proxyctl node service recover [--type vless-reality|hysteria2] [--abandon]")
		return 0
	}
	parsed, err := StrictScan(args, []FlagSpec{
		{Name: "type", Kind: FlagString},
		{Name: "abandon", Kind: FlagBool},
	}, 0)
	if err == nil {
		err = CheckAbandonPlacement(parsed, true)
	}
	svcType := "vless-reality"
	if err == nil {
		svcType, err = parseServiceType(parsed)
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	params := realitynode.RecoverParams{Abandon: parsed.Bool("abandon")}

	if !rt.requireRoot(stderr) {
		return 1
	}
	ctx, cancel := rt.newContext()
	defer cancel()

	if svcType == "hysteria2" {
		lease, err := rt.acquire(ctx, hostlock.L1, hostlock.L4)
		if err != nil {
			fmt.Fprintln(stderr, "error: another operation is in progress:", err)
			return 1
		}
		defer lease.Release()
		return reportHy2Result(hy2node.Recover(ctx, rt.hy2Env(), hy2node.RecoverPlan{Abandon: parsed.Bool("abandon")}), stdout, stderr)
	}

	env := rt.newEnv()
	if err := realitynode.PrecheckRecover(env); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	lease, err := rt.acquire(ctx, hostlock.L1, hostlock.L3)
	if err != nil {
		fmt.Fprintln(stderr, "error: another operation is in progress:", err)
		return 1
	}
	defer lease.Release()

	// RunRecover re-checks that the state is still "unfinished transaction"
	// under the locks (§8's table).
	result := realitynode.RunRecover(ctx, env, params)
	return reportServiceResult(result, stdout, stderr)
}
