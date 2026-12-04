package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/health/remote"
	"github.com/hlpclg/singbox-sub-manager/internal/hostlock"
	"github.com/hlpclg/singbox-sub-manager/internal/hy2node"
	"github.com/hlpclg/singbox-sub-manager/internal/nodes"
	"github.com/hlpclg/singbox-sub-manager/internal/publish"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/role"
	"golang.org/x/term"
)

// defaultNodesPath is a var, not a const, so tests can redirect the
// "default nodes.conf" identity check (spec §11.2) into a temp directory
// without touching /etc.
var defaultNodesPath = "/etc/singbox-sub-manager/nodes.conf"

// Fixed production paths for the legacy-journal guard (spec §10.3's publish
// transaction area, created by internal/publish since Task 9): the same
// names internal/publish's TxnDirName and TombstonePrefix produce under the
// state directory.
const (
	publishTxnDir   = "/var/lib/singbox-sub-manager/" + publish.TxnDirName
	publishTombGlob = "/var/lib/singbox-sub-manager/" + publish.TombstonePrefix + "*"
)

// nodeLockEnv is the injectable seam for the default-nodes.conf lock and
// legacy-instance/publish guard (spec §11.2, §11.5). Production wires real
// hostlock and internal/realitynode; tests replace it wholesale so they
// never touch /run/lock, /etc, /var/lib, or /usr/local.
type nodeLockEnv struct {
	lockPaths       hostlock.Paths
	acquire         func(ctx context.Context, paths hostlock.Paths, opts hostlock.AcquireOptions, levels ...hostlock.Level) (*hostlock.Lease, error)
	detectRole      func() role.Result
	realityRoots    realitynode.Roots
	realityFS       realitynode.StateFS
	hy2Roots        hy2node.Roots
	hy2FS           hy2node.StateFS
	publishTxnDir   string
	publishTombGlob string
}

var newNodeLockEnv = productionNodeLockEnv

func productionNodeLockEnv() nodeLockEnv {
	return nodeLockEnv{
		lockPaths: hostlock.ProdPaths(),
		acquire:   hostlock.Acquire,
		detectRole: func() role.Result {
			return role.DetectSubscriptionCenter(role.OSFS(), role.ProdPaths())
		},
		realityRoots:    realitynode.ProdRoots(),
		realityFS:       realitynode.OSStateFS(),
		hy2Roots:        hy2node.ProdRoots(),
		hy2FS:           hy2node.OSStateFS(),
		publishTxnDir:   publishTxnDir,
		publishTombGlob: publishTombGlob,
	}
}

// isDefaultNodesPath implements spec §11.2's "默认" identity check: compare
// by os.SameFile when both paths exist, otherwise compare Abs(path) with
// the parent directory symlink-resolved, matching the same equivalence
// rule for a not-yet-created default file, a relative path, or a symlink.
func isDefaultNodesPath(path string) (bool, error) {
	if path == defaultNodesPath {
		return true, nil
	}
	pInfo, pErr := os.Stat(path)
	dInfo, dErr := os.Stat(defaultNodesPath)
	if pErr == nil && dErr == nil {
		return os.SameFile(pInfo, dInfo), nil
	}
	pResolved, err := resolveForPathIdentity(path)
	if err != nil {
		return false, err
	}
	dResolved, err := resolveForPathIdentity(defaultNodesPath)
	if err != nil {
		return false, err
	}
	return pResolved == dResolved, nil
}

func resolveForPathIdentity(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	dir, file := filepath.Split(abs)
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		// The parent directory does not exist (or is unreadable): there is
		// no symlink to resolve, so the absolute path itself is the best
		// available identity. Two paths in this state compare equal only
		// when their absolute forms already matched exactly.
		return abs, nil
	}
	return filepath.Join(realDir, file), nil
}

// publishTxnGuardReason enforces the top-level publish-transaction protection
// (spec §4.2): refuse unconditionally whenever a leftover publish transaction
// directory (including a dangling symlink, matching internal/publish's Lstat
// check) or tombstone exists, even if no Reality/Hy2 instance is present.
func publishTxnGuardReason(publishTxnDir, publishTombGlob string) string {
	if _, err := os.Lstat(publishTxnDir); err == nil {
		return "a leftover publish transaction exists; run `proxyctl node publish --recover` first"
	}
	if matches, _ := filepath.Glob(publishTombGlob); len(matches) > 0 {
		return "a leftover publish transaction tombstone exists; run `proxyctl node publish --recover` first"
	}
	return ""
}

// readTrustedRealityListenPort reads and validates instance.json.listen_port
// from a Reality instance already classified as Installed or
// UninstalledKeepIdentity.
func readTrustedRealityListenPort(roots realitynode.Roots, fsys realitynode.StateFS) (int, error) {
	data, err := fsys.ReadFile(roots.Instance)
	if err != nil {
		return 0, err
	}
	var inst realitynode.InstanceFile
	if err := json.Unmarshal(data, &inst); err != nil {
		return 0, err
	}
	if inst.Schema != 1 || inst.ListenPort < 1 || inst.ListenPort > 65535 {
		return 0, fmt.Errorf("invalid instance.json schema=%d listen_port=%d", inst.Schema, inst.ListenPort)
	}
	return inst.ListenPort, nil
}

// restoreGuardReason implements spec §4.2 item 2 for proxyctl restore:
// first enforce publish-transaction protection unconditionally, then inspect
// Reality instance state (allowing clean non-80/443 coexistence while
// refusing unfinished transactions, inconsistent assets, and 80/443 instances).
func restoreGuardReason(roots realitynode.Roots, fsys realitynode.StateFS, publishTxnDir, publishTombGlob string) string {
	return restoreGuardReasonWithHy2(roots, fsys, hy2node.Roots{}, hy2node.StateFS{}, publishTxnDir, publishTombGlob)
}

func restoreGuardReasonWithHy2(
	roots realitynode.Roots,
	fsys realitynode.StateFS,
	hy2Roots hy2node.Roots,
	hy2FS hy2node.StateFS,
	publishTxnDir, publishTombGlob string,
) string {
	if reason := publishTxnGuardReason(publishTxnDir, publishTombGlob); reason != "" {
		return reason
	}
	state := realitynode.DetectInstanceState(fsys, roots)
	switch state.Status {
	case realitynode.StatusNotInstalled:
		// ok
	case realitynode.StatusUnfinishedTxn:
		return "this host has an unfinished Reality node instance transaction; run `proxyctl node service recover` first"
	case realitynode.StatusInconsistent:
		return "this host has inconsistent Reality node instance traces; refusing to write here"
	case realitynode.StatusInstalled, realitynode.StatusUninstalledKeepIdentity:
		port, err := readTrustedRealityListenPort(roots, fsys)
		if err != nil {
			return fmt.Sprintf("this host has a Reality node instance whose listen_port cannot be trusted (%v); refusing to restore here", err)
		}
		if port == 80 || port == 443 {
			return fmt.Sprintf("this host has a Reality node instance configured on port %d (conflicts with subscription center TCP 80/443); refusing to restore here", port)
		}
	default:
		return "this host has Reality node instance traces; refusing to write here"
	}
	if hy2Roots.Manifest != "" && hy2FS.Stat != nil {
		hstate := hy2node.DetectInstanceState(hy2FS, hy2Roots)
		switch hstate.Status {
		case hy2node.StatusNotInstalled, hy2node.StatusInstalled, hy2node.StatusUninstalledKeepIdentity:
			return ""
		case hy2node.StatusUnfinishedTxn:
			return "this host has an unfinished Hysteria2 node instance transaction; run `proxyctl node service recover --type hysteria2` first"
		default:
			return "this host has inconsistent Hysteria2 node instance traces; refusing to write here"
		}
	}
	return ""
}

// defaultNodesGuardReason implements spec §4.2 item 4 for default nodes.conf
// compat CRUD: enforce publish-transaction protection unconditionally, and
// refuse only on standalone node hosts (role == StatusNo with Reality/Hy2 assets);
// co-hosted subscription centers (role == StatusYes) are allowed.
func defaultNodesGuardReason(detectRole func() role.Result, roots realitynode.Roots, fsys realitynode.StateFS, publishTxnDir, publishTombGlob string) string {
	return defaultNodesGuardReasonWithHy2(detectRole, roots, fsys, hy2node.Roots{}, hy2node.StateFS{}, publishTxnDir, publishTombGlob)
}

func defaultNodesGuardReasonWithHy2(
	detectRole func() role.Result,
	roots realitynode.Roots,
	fsys realitynode.StateFS,
	hy2Roots hy2node.Roots,
	hy2FS hy2node.StateFS,
	publishTxnDir, publishTombGlob string,
) string {
	if reason := publishTxnGuardReason(publishTxnDir, publishTombGlob); reason != "" {
		return reason
	}
	r := role.Result{Status: role.StatusNo}
	if detectRole != nil {
		r = detectRole()
	}
	if r.Status == role.StatusNo {
		state := realitynode.DetectInstanceState(fsys, roots)
		if state.Status != realitynode.StatusNotInstalled {
			return "this host has Reality node instance traces and is not a subscription center; refusing to write default nodes.conf here"
		}
		if hy2Roots.Manifest != "" && hy2FS.Stat != nil {
			hstate := hy2node.DetectInstanceState(hy2FS, hy2Roots)
			if hstate.Status != hy2node.StatusNotInstalled {
				return "this host has Hysteria2 node instance traces and is not a subscription center; refusing to write default nodes.conf here"
			}
		}
	}
	return ""
}

// withDefaultNodesLock runs fn immediately, unlocked, for any --nodes path
// other than the default nodes.conf (unchanged pre-v0.10 behavior). For the
// default path, it takes L1 (spec §11.2) and rejects with exit 1 if the
// guard finds a reason to, before ever calling fn — so a rejection
// never touches the file. Interactive prompting for missing fields (node
// add) must happen before this is called: spec §4.4 requires prompting to
// finish, unlocked, before L1 is taken.
func withDefaultNodesLock(path string, stderr io.Writer, fn func() int) int {
	isDefault, err := isDefaultNodesPath(path)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if !isDefault {
		return fn()
	}

	env := newNodeLockEnv()
	lease, err := env.acquire(context.Background(), env.lockPaths, hostlock.AcquireOptions{}, hostlock.L1)
	if err != nil {
		fmt.Fprintln(stderr, "error: another operation is in progress:", err)
		return 1
	}
	defer lease.Release()

	if reason := defaultNodesGuardReasonWithHy2(env.detectRole, env.realityRoots, env.realityFS, env.hy2Roots, env.hy2FS, env.publishTxnDir, env.publishTombGlob); reason != "" {
		fmt.Fprintln(stderr, "error:", reason)
		return 1
	}
	return fn()
}

func nodeUsage(stderr io.Writer) int {
	fmt.Fprintln(stderr, "usage: proxyctl node <list|add|edit|remove|enable|disable|migrate|publish|service> [args]")
	return 2
}

func cmdNode(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		// No arguments: the interactive menu on a terminal (spec §4.4),
		// otherwise the usage text and exit 2, as before.
		return cmdNodeMenu(stdout, stderr)
	}
	// add/edit/enable/disable/remove run in strict mode (publish after the
	// change, spec §10) when a --publish token appears in flag position
	// (§4.5); otherwise they are the unchanged compat-mode commands below.
	switch args[0] {
	case "add", "edit", "enable", "disable", "remove":
		if isStrictCRUD(args[0], args[1:]) {
			return cmdNodePublishCRUD(args[0], args[1:], stdout, stderr)
		}
	}
	switch args[0] {
	case "list":
		return cmdNodeList(args[1:], stdout, stderr)
	case "enable":
		return cmdNodeSetEnabled(args[1:], stdout, stderr, true)
	case "disable":
		return cmdNodeSetEnabled(args[1:], stdout, stderr, false)
	case "remove":
		return cmdNodeRemove(args[1:], stdout, stderr)
	case "add":
		return cmdNodeAdd(args[1:], stdout, stderr)
	case "edit":
		return cmdNodeEdit(args[1:], stdout, stderr)
	case "publish":
		return cmdNodePublish(args[1:], stdout, stderr)
	case "test":
		return cmdNodeTest(args[1:], stdout, stderr)
	case "migrate":
		return cmdNodeMigrate(args[1:], stdout, stderr)
	case "service":
		return cmdNodeService(args[1:], stdout, stderr)
	default:
		return nodeUsage(stderr)
	}
}

// extractNodesFlag pulls a "--nodes PATH" (or "--nodes=PATH") flag out of args
// wherever it appears and returns the remaining positional args. This is
// needed because commands like "node disable NAME --nodes PATH" place a
// positional argument before the flag, which the standard library's
// flag.FlagSet cannot parse in a single pass (it stops at the first non-flag
// argument and treats everything after it as positional too).
func extractNodesFlag(args []string, stderr io.Writer) (path string, rest []string, ok bool) {
	path = defaultNodesPath
	rest = make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--nodes" || a == "-nodes":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "error: flag needs an argument: -nodes")
				return "", nil, false
			}
			path = args[i+1]
			i++
		case strings.HasPrefix(a, "--nodes="):
			path = strings.TrimPrefix(a, "--nodes=")
		case strings.HasPrefix(a, "-nodes="):
			path = strings.TrimPrefix(a, "-nodes=")
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "error: unknown flag: %s\n", a)
			return "", nil, false
		default:
			rest = append(rest, a)
		}
	}
	return path, rest, true
}

// loadForMutation reads the node file and refuses to proceed on legacy format.
func loadForMutation(path string, stderr io.Writer) ([]nodes.Node, bool) {
	ns, format, err := nodes.Load(path)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return nil, false
	}
	if format == nodes.FormatLegacy {
		fmt.Fprintln(stderr, "error: legacy nodes.conf detected; run 'proxyctl node migrate' first")
		return nil, false
	}
	return ns, true
}

func cmdNodeList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("node list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("nodes", defaultNodesPath, "node configuration file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ns, _, err := nodes.Load(*path)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTYPE\tSERVER:PORT\tSNI\tENABLED")
	for _, n := range ns {
		typ := n.Type
		if typ == "" {
			typ = nodes.TypeHysteria2
		}
		fmt.Fprintf(tw, "%s\t%s\t%s:%d\t%s\t%t\n", n.Name, typ, n.Server, n.Port, n.SNI, n.Enabled)
	}
	tw.Flush()
	return 0
}

func cmdNodeSetEnabled(args []string, stdout, stderr io.Writer, enabled bool) int {
	path, rest, ok := extractNodesFlag(args, stderr)
	if !ok {
		return 2
	}
	if len(rest) < 1 {
		fmt.Fprintln(stderr, "error: node name required")
		return 2
	}
	name := rest[0]
	return withDefaultNodesLock(path, stderr, func() int {
		ns, ok := loadForMutation(path, stderr)
		if !ok {
			return 1
		}
		updated, err := nodes.SetEnabled(ns, name, enabled)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if err := nodes.WriteFile(path, updated); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "node %q enabled=%t\n", name, enabled)
		return 0
	})
}

func cmdNodeRemove(args []string, stdout, stderr io.Writer) int {
	path, rest, ok := extractNodesFlag(args, stderr)
	if !ok {
		return 2
	}
	if len(rest) < 1 {
		fmt.Fprintln(stderr, "error: node name required")
		return 2
	}
	name := rest[0]
	return withDefaultNodesLock(path, stderr, func() int {
		ns, ok := loadForMutation(path, stderr)
		if !ok {
			return 1
		}
		updated, err := nodes.Remove(ns, name)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if err := nodes.WriteFile(path, updated); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "removed node %q\n", name)
		return 0
	})
}

func isTTY(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}

func promptLine(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	r := bufio.NewReader(os.Stdin)
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func promptSecret(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// resolveField returns the flag value if non-empty; otherwise prompts on a TTY,
// or records a missing-field error when non-interactive.
func resolveField(name, val string, secret bool, missing *[]string) string {
	if val != "" {
		return val
	}
	if !isTTY(os.Stdin) {
		*missing = append(*missing, name)
		return ""
	}
	var got string
	if secret {
		got, _ = promptSecret(fmt.Sprintf("%s: ", name))
	} else {
		got, _ = promptLine(fmt.Sprintf("%s: ", name))
	}
	return got
}

func cmdNodeAdd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("node add", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("nodes", defaultNodesPath, "node configuration file")
	name := fs.String("name", "", "node name")
	nodeType := fs.String("type", "hysteria2", "node type: hysteria2 or vless-reality")
	server := fs.String("server", "", "server address")
	port := fs.Int("port", 0, "port")
	password := fs.String("password", "", "password")
	obfs := fs.String("obfs-password", "", "obfs password")
	sni := fs.String("sni", "", "sni")
	uuid := fs.String("uuid", "", "uuid (vless-reality)")
	publicKey := fs.String("public-key", "", "reality public key (vless-reality)")
	shortID := fs.String("short-id", "", "reality short id (vless-reality, optional)")
	enabled := fs.Bool("enabled", true, "enabled")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	typ := nodes.NodeType(*nodeType)
	if typ != nodes.TypeHysteria2 && typ != nodes.TypeVlessReality {
		fmt.Fprintf(stderr, "error: unknown --type %q\n", *nodeType)
		return 2
	}

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	switch typ {
	case nodes.TypeHysteria2:
		if set["uuid"] || set["public-key"] || set["short-id"] {
			fmt.Fprintln(stderr, "error: --uuid/--public-key/--short-id are not allowed with --type hysteria2")
			return 2
		}
	case nodes.TypeVlessReality:
		if set["password"] || set["obfs-password"] {
			fmt.Fprintln(stderr, "error: --password/--obfs-password are not allowed with --type vless-reality")
			return 2
		}
	}

	var missing []string
	nName := resolveField("name", *name, false, &missing)
	nServer := resolveField("server", *server, false, &missing)
	nSNI := resolveField("sni", *sni, false, &missing)

	var nPassword, nObfs, nUUID, nPublicKey string
	switch typ {
	case nodes.TypeHysteria2:
		nPassword = resolveField("password", *password, true, &missing)
		nObfs = resolveField("obfs-password", *obfs, true, &missing)
	case nodes.TypeVlessReality:
		nUUID = resolveField("uuid", *uuid, true, &missing)
		nPublicKey = resolveField("public-key", *publicKey, true, &missing)
	}
	nShortID := *shortID

	nPort := *port
	if nPort == 0 {
		if !isTTY(os.Stdin) {
			missing = append(missing, "port")
		} else if v, err := promptLine("port: "); err == nil {
			nPort, _ = strconv.Atoi(v)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(stderr, "error: missing required field(s): %s\n", strings.Join(missing, ", "))
		return 2
	}

	return withDefaultNodesLock(*path, stderr, func() int {
		ns, ok := loadForMutation(*path, stderr)
		if !ok {
			return 1
		}
		updated, err := nodes.Add(ns, nodes.Node{
			Name: nName, Type: typ, Server: nServer, Port: nPort,
			Password: nPassword, ObfsPassword: nObfs,
			UUID: nUUID, PublicKey: nPublicKey, ShortID: nShortID,
			SNI: nSNI, Enabled: *enabled,
		})
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if err := nodes.WriteFile(*path, updated); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "added node %q\n", nName)
		return 0
	})
}

// cmdNodeEdit expects the node name as a leading positional argument, e.g.
// "node edit JP --port 8888 --nodes PATH". flag.FlagSet.Parse stops at the
// first non-flag argument, so calling fs.Parse on the full args slice would
// treat "JP" as ending the flag section and silently ignore every flag that
// follows it. To avoid that, the positional name is pulled off args[0]
// ourselves before handing the remainder to fs.Parse.
func cmdNodeEdit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("node edit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("nodes", defaultNodesPath, "node configuration file")
	newName := fs.String("name", "", "new node name")
	server := fs.String("server", "", "server address")
	port := fs.Int("port", 0, "port")
	password := fs.String("password", "", "password")
	obfs := fs.String("obfs-password", "", "obfs password")
	sni := fs.String("sni", "", "sni")
	uuid := fs.String("uuid", "", "uuid")
	publicKey := fs.String("public-key", "", "reality public key")
	shortID := fs.String("short-id", "", "reality short id")
	var enabled bool
	fs.BoolVar(&enabled, "enabled", true, "enabled")

	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, "error: node name required")
		return 2
	}
	target := args[0]
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	// Track which flags were explicitly set so unset flags leave fields untouched.
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	return withDefaultNodesLock(*path, stderr, func() int {
		ns, ok := loadForMutation(*path, stderr)
		if !ok {
			return 1
		}
		idx, found := nodes.Find(ns, target)
		if !found {
			fmt.Fprintf(stderr, "error: node %q not found\n", target)
			return 1
		}
		n := ns[idx]

		switch n.Type {
		case nodes.TypeVlessReality:
			if set["password"] || set["obfs-password"] {
				fmt.Fprintln(stderr, "error: --password/--obfs-password are not allowed on a vless-reality node")
				return 2
			}
		default:
			if set["uuid"] || set["public-key"] || set["short-id"] {
				fmt.Fprintln(stderr, "error: --uuid/--public-key/--short-id are not allowed on a hysteria2 node")
				return 2
			}
		}

		if set["name"] {
			n.Name = *newName
		}
		if set["server"] {
			n.Server = *server
		}
		if set["port"] {
			n.Port = *port
		}
		if set["password"] {
			n.Password = *password
		}
		if set["obfs-password"] {
			n.ObfsPassword = *obfs
		}
		if set["sni"] {
			n.SNI = *sni
		}
		if set["uuid"] {
			n.UUID = *uuid
		}
		if set["public-key"] {
			n.PublicKey = *publicKey
		}
		if set["short-id"] {
			n.ShortID = *shortID
		}
		if set["enabled"] {
			n.Enabled = enabled
		}

		updated, err := nodes.Replace(ns, target, n)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if err := nodes.WriteFile(*path, updated); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "updated node %q\n", n.Name)
		return 0
	})
}

func cmdNodeMigrate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("node migrate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("nodes", defaultNodesPath, "node configuration file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	return withDefaultNodesLock(*path, stderr, func() int {
		ns, format, err := nodes.Load(*path)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		switch format {
		case nodes.FormatSectioned:
			fmt.Fprintln(stdout, "already in sectioned format; nothing to do")
			return 0
		case nodes.FormatEmpty:
			fmt.Fprintln(stderr, "error: no nodes to migrate")
			return 1
		}
		if err := nodes.WriteFile(*path, ns); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "migrated %d node(s); backup at %s.bak\n", len(ns), *path)
		return 0
	})
}

func cmdNodeTest(args []string, stdout, stderr io.Writer) int {
	path, rest, ok := extractNodesFlag(args, stderr)
	if !ok {
		return 2
	}
	if len(rest) < 1 {
		fmt.Fprintln(stderr, "error: node name required")
		return 2
	}
	name := rest[0]
	ns, err := nodes.ParseFile(path)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 3
	}
	idx, found := nodes.Find(ns, name)
	if !found {
		fmt.Fprintf(stderr, "error: node %q not found\n", name)
		return 3
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = remote.CheckNode(ctx, ns[idx])
	if err != nil {
		fmt.Fprintf(stdout, "FAIL  %s  %v\n", ns[idx].Name, err)
		return 1
	}
	fmt.Fprintf(stdout, "PASS  %s  available\n", ns[idx].Name)
	return 0
}
