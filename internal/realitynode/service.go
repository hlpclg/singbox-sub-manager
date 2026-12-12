// Package realitynode: service*.go implements design spec §8.1 (install),
// §8.2 (reinstall) and §8.3 (show) — Task 7's instance lifecycle, built
// entirely on internal/transaction's already-reviewed journal, safe-path
// primitives and recovery engine (Task 4/5), this package's own download/
// config/systemd/selfcheck building blocks (Task 6), and its read-only
// state/identity helpers (Task 2). Task 8 adds uninstall, uninstall --purge
// (with export.go's --export-backup) and recover [--abandon] (§8.4-§8.6)
// across service_uninstall.go and service_recover.go, on the very same
// planner/Recoverer machinery.
//
// Every forward step the service lifecycle executes is first appended to the
// transaction's journal in "pending" status and persisted (via the shared
// Store, spec §7.1's "先登记后执行"), then executed through the Engine
// (which itself drives pending->started->done and re-verifies the
// ancestor chain immediately before every mutation, spec §7.1/§7.2). These
// files never bypass that discipline: they never write a managed path
// directly, and the only filesystem access outside the Engine's own
// primitives is (a) the one-time bootstrap read of already-existing
// ancestor directories' identity, needed to seed Journal.DirIDs before any
// step can run against them (documented on probeIdentity in service_txn.go),
// and (b) plain, non-managed access to the transaction area's own internal
// dl/ and client/ subdirectories (spec §7.3: "事务区内部...不参与篡改判定").
//
// Once a transaction begins, the lifecycle has exactly one way to finish,
// success or failure: persist whatever progress was made, then call
// transaction.Recoverer.Recover (or RecoverDetached, under cancellation).
// Recover already implements every one of spec §7.4's cases from the
// journal's own recorded phase alone (nothing has been modified yet ->
// OutcomeNoChange; something was -> roll back -> OutcomeRolledBack; this
// call itself reached the commit point -> OutcomeCommitted) — the lifecycle
// never re-derives that decision itself.
package realitynode

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"golang.org/x/sys/unix"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SystemdFull is every systemd operation Install/Reinstall/Show need: the
// six methods transaction.Systemd requires for recovery, plus ActiveState/
// MainPID (the §9.2 gate) and Start (§8.1 step 6's initial start).
// realitynode.Systemctl (systemd.go) implements it.
type SystemdFull interface {
	transaction.Systemd
	ActiveState(ctx context.Context, unit string) (string, error)
	MainPID(ctx context.Context, unit string) (int, error)
	Start(ctx context.Context, unit string) error
}

// Env bundles every dependency Install/Reinstall/Show need, all
// injectable so the default test suite touches no real root filesystem,
// systemd, network or clock (spec §14.1: "systemd、下载器、外部命令执行
// 器、HTTP客户端和时钟都通过接口注入").
type Env struct {
	Roots Roots
	FS    StateFS

	// TrustedOwnerUID/TrustedOwnerGID are the uid/gid every trusted root
	// (and every pre-existing asset directory this package bootstraps
	// identity for) must be owned by, and the owner every asset this
	// package creates is written as: 0/0 in production, the current euid/
	// egid in a non-root test (plan: "非root测试用临时目录作可信根，属主取
	// 当前uid"). They are two separate fields (not one, reused for both)
	// because a non-root test process's uid and gid are not generally
	// numerically equal, unlike production's root:root.
	TrustedOwnerUID int
	TrustedOwnerGID int

	Rand     io.Reader        // crypto/rand.Reader in production (identity generation)
	Now      func() time.Time // time.Now in production
	NewTxnID func() string    // random lowercase-hex txn id; nil uses a crypto/rand-backed default

	GOOS, GOARCH      string
	SystemdAvailable  func() bool
	OSRelease         func() (id, versionID string, err error)
	UFWActive         func() (bool, error) // best-effort: err means "could not tell", not fatal
	CheckDiskSpace    func(path string, minBytes uint64) error
	CheckPortBindable func(port int) (ok bool, detail string) // net.Listen("tcp4","0.0.0.0:<port>")

	Downloader Downloader
	Runner     CommandRunner
	Systemd    SystemdFull
	Proc       ProcReader
	Clock      Clock

	InterfaceLister InterfaceLister
	Resolver        Resolver
	PortRange       PortRangeReader
	PortBind        PortBinder
	RandIntn        RandIntn

	TLSDialer TLSDialer
	// DataPath supplies every DataPathConfig field that does NOT vary per
	// call (Listen, FreePort, HTTPClientFactory, RandBytes, EgressURL,
	// ClientStartGrace, Occupant, DestDialer, NewTimeout) — production
	// leaves it zero-valued, letting DataPathConfig's own accessor methods
	// (selfcheck.go) fall back to real implementations; tests set these
	// fields directly. Install/Reinstall copy it and fill in the per-call
	// fields (ListenPort, SelfcheckPort, SNI, UUID, PrivateKey, ShortID,
	// ClientBinaryPath, ClientConfigDir, ClientConfigName).
	DataPath DataPathConfig

	NewTimeout TimeoutFunc

	GatePollBudget   time.Duration
	GatePollInterval time.Duration

	// RollbackBudget overrides the independent 120 s rollback budget (spec
	// §13.2) of every Recoverer this Env builds (forward failure paths and
	// recover alike); zero means the spec's 120 s. Tests inject a short one so
	// a hung systemctl ends in exit 5 without a real two-minute wait.
	RollbackBudget time.Duration

	// ProxyctlVersion is the compiled-in proxyctl Version, used by Show
	// (spec §8.3) only for its own diagnostics; the actual mismatch hint
	// compares manifest.SingboxCurrent against PinnedVersion.
	ProxyctlVersion string

	// PinnedVersion/PinnedSHA256ForArch override this package's compiled-in
	// SingboxVersion/PinnedSHA256 (download.go) — the "target version" a
	// plain install, and a reinstall with no explicit --singbox-version/
	// --singbox-sha256, download and verify against. Both are nil/empty in
	// production, which is what makes Install/Reinstall use the real
	// compiled-in pinned release; tests inject a fake version/hash pair
	// matching a locally-built fake "sing-box" so the full download-verify-
	// write sequence can run against a real (if fake) binary without
	// network access or the real ~40MB release asset (spec §14.1's
	// "下载器...可注入" extends naturally to which release is pinned, since
	// nothing else about §6/§8.1's mechanics depends on the specific
	// version or hash value).
	PinnedVersion       string
	PinnedSHA256ForArch func(goarch string) (string, bool)
}

func (e *Env) pinnedVersion() string {
	if e.PinnedVersion != "" {
		return e.PinnedVersion
	}
	return SingboxVersion
}

func (e *Env) pinnedSHA256(goarch string) (string, bool) {
	if e.PinnedSHA256ForArch != nil {
		return e.PinnedSHA256ForArch(goarch)
	}
	return PinnedSHA256(goarch)
}

func (e *Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Env) newTxnID() string {
	if e.NewTxnID != nil {
		return e.NewTxnID()
	}
	var b [8]byte
	_, _ = io.ReadFull(rand.Reader, b[:])
	return hex.EncodeToString(b[:])
}

func (e *Env) randReader() io.Reader {
	if e.Rand != nil {
		return e.Rand
	}
	return rand.Reader
}

// --- Outcome / result types ---

// Result is what Install/Reinstall/Show return to the CLI layer (Task 7's
// own cmd/proxyctl/node_service.go). It distinguishes "failed before any
// managed path was modified", "engine-reported outcome" and "needs manual
// intervention" without the caller parsing error text, per the plan's
// "内部命令结果区分修改前失败、已恢复、需介入，不靠错误字符串映射".
//
// Exit-code contract (spec §13.1), applied by cmd/proxyctl:
//   - PreTransaction: exit 1 (nothing managed was modified; includes a
//     transaction that was opened and then removed with OutcomeNoChange).
//   - Err != nil && !PreTransaction: exit 5 — a transaction had begun and
//     this process could not confirm it was recovered (tamper, gate,
//     timeout, or any other Recover failure); TxnDir names what is left.
//   - HasOutcome: OutcomeRolledBack -> 4, OutcomeCommitted -> 0.
//   - none of the above: plain success (Show), exit 0.
type Result struct {
	PreTransaction bool
	Outcome        transaction.Outcome
	HasOutcome     bool
	Err            error
	// Cause explains why an automatic rollback (or a no-change removal of
	// the transaction area) happened; it never changes the exit code.
	Cause error
	// TxnDir is the transaction area path a caller must point the operator
	// at when Err is set after a transaction began (exit 5).
	TxnDir string
	// Stdout is the paste-able command block (spec §10.1) to print on a
	// successful (OutcomeCommitted) install/reinstall, or Show's report.
	Stdout string
	// Warnings are stderr-only lines (egress probe failure, ufw active,
	// security-group reminder, version-mismatch reinstall hint) that never
	// change the exit code.
	Warnings []string
	// Notices are informational stderr lines printed on success (unlike
	// Warnings, without a "warning:" prefix): what uninstall left alone, what
	// recover did.
	Notices []string
	// Recovered/RecoveredOutcome describe a successful `recover`: it always
	// exits 0 whichever way the leftover transaction was resolved, so the
	// engine's Outcome is reported here rather than in Outcome/HasOutcome
	// (whose RolledBack means exit 4).
	Recovered        bool
	RecoveredOutcome transaction.Outcome
}

func preTxnFail(err error) Result { return Result{PreTransaction: true, Err: err} }

// ExitCode is spec §13.1's process exit code for a finished command, decided
// purely from Result's typed fields (never from error text). It is the
// single mapping cmd/proxyctl applies, exported so the lifecycle tests can
// assert exit codes at the level the spec states them.
func (r Result) ExitCode() int {
	switch {
	case r.PreTransaction:
		return 1
	case r.Err != nil:
		return 5
	case r.HasOutcome:
		switch r.Outcome {
		case transaction.OutcomeRolledBack:
			return 4
		case transaction.OutcomeNoChange:
			return 1
		}
	}
	return 0
}

// --- platform / environment prechecks (spec §8.1) ---

// minInstallDiskBytes is this Task's own implementation choice (the spec
// only says "磁盘空间足够" without a figure): comfortably above the sum of
// a sing-box release tarball, its extracted binary kept in two versions,
// and every other small managed file.
const minInstallDiskBytes = 200 * 1024 * 1024

func checkPlatform(env *Env) error {
	goos := env.GOOS
	if goos == "" {
		goos = "linux"
	}
	if goos != "linux" {
		return fmt.Errorf("realitynode: unsupported OS %q (only linux is supported)", goos)
	}
	arch := env.GOARCH
	if arch != "amd64" && arch != "arm64" {
		return fmt.Errorf("realitynode: unsupported architecture %q (only amd64/arm64 are supported)", arch)
	}
	if env.SystemdAvailable != nil && !env.SystemdAvailable() {
		return errors.New("realitynode: systemd is not available on this host")
	}
	if env.OSRelease != nil {
		id, ver, err := env.OSRelease()
		if err != nil {
			return fmt.Errorf("realitynode: could not determine OS release: %w", err)
		}
		if err := checkSupportedOSRelease(id, ver); err != nil {
			return err
		}
	}
	return nil
}

// checkSupportedOSRelease mirrors install-proxy.sh's require_supported_os
// (Debian 12; Ubuntu 22.04/24.04/26.04) — spec §8.1: "OS满足与安装器相同的支持
// 范围".
func checkSupportedOSRelease(id, versionID string) error {
	switch id {
	case "ubuntu":
		if versionID != "22.04" && versionID != "24.04" && versionID != "26.04" {
			return fmt.Errorf("realitynode: only Ubuntu 22.04, 24.04, and 26.04 are supported (got %q)", versionID)
		}
	case "debian":
		if versionID != "12" {
			return fmt.Errorf("realitynode: only Debian 12 is supported (got %q)", versionID)
		}
	default:
		return fmt.Errorf("realitynode: only Ubuntu and Debian are supported (got %q)", id)
	}
	return nil
}

// ParseOSRelease parses /etc/os-release content into (ID, VERSION_ID),
// exported so cmd/proxyctl's production Env wiring and this package's own
// tests share one implementation.
func ParseOSRelease(content string) (id, versionID string) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		var key, val string
		if idx := strings.IndexByte(line, '='); idx >= 0 {
			key, val = line[:idx], line[idx+1:]
		} else {
			continue
		}
		val = strings.Trim(val, `"`)
		switch key {
		case "ID":
			id = val
		case "VERSION_ID":
			versionID = val
		}
	}
	return id, versionID
}

func defaultCheckDiskSpace(path string, minBytes uint64) error {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return fmt.Errorf("realitynode: statfs %s: %w", path, err)
	}
	avail := uint64(st.Bavail) * uint64(st.Bsize)
	if avail < minBytes {
		return fmt.Errorf("realitynode: insufficient disk space at %s: %d bytes available, want at least %d", path, avail, minBytes)
	}
	return nil
}

// defaultCheckPortBindable implements spec §8.1's "net.Listen(tcp4,
// 0.0.0.0:<listen_port>)成功后立即关闭".
func defaultCheckPortBindable(port int) (bool, string) {
	l, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return false, err.Error()
	}
	_ = l.Close()
	return true, ""
}

// --- manifest construction (spec §5.2) ---

func fileEntry(path string, mode os.FileMode, uid, gid uint32, sha256Hex string) ManifestEntry {
	return ManifestEntry{Path: path, Mode: uint32(mode.Perm()), UID: int(uid), GID: int(gid), SHA256: sha256Hex}
}
func dirEntry(path string, mode os.FileMode, uid, gid uint32) ManifestEntry {
	return ManifestEntry{Path: path, Mode: uint32(mode.Perm()), UID: int(uid), GID: int(gid)}
}
func dynamicEntry(path string, mode os.FileMode, uid, gid uint32) ManifestEntry {
	return ManifestEntry{Path: path, Mode: uint32(mode.Perm()), UID: int(uid), GID: int(gid), Schema: dynamicFileSchema}
}

func hashHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// lifecycleHook is a process-global test seam, mirroring
// internal/transaction's own stepHook/persistHook idiom (crash_test.go):
// a no-op in production, and overridden by a test process re-exec'd as
// the crashing side of a scenario to os.Exit(1) at a named point in
// Install/Reinstall's own orchestration (distinct from, and layered on
// top of, the Engine's own lower-level primitive crash points that
// Task 4/5's crash matrix already covers exhaustively at the engine
// level). This package's tests must not use t.Parallel while overriding
// it, for the same reason as every other consumer of this pattern in this
// repository.
var lifecycleHook = func(point string) error { return nil }

// --- relative-path layout shared by Install and Reinstall ---

// instanceLayout names every managed path's target key and relative path
// under its trusted root, derived from Roots so an injected test Roots
// (different base directories, same leaf names — matching ProdRoots'
// convention) works unchanged.
type instanceLayout struct {
	roots   Roots
	version string

	unitRel, configDirRel, configRel                    string
	stateDirRel, secretsRel, instanceRel, manifestRel   string
	binDirRel, versionsDirRel, versionDirRel, binaryRel string
}

func newInstanceLayout(roots Roots, version string) instanceLayout {
	configDirRel := filepath.Base(roots.ConfigDir)
	stateDirRel := filepath.Base(roots.StateDir)
	binDirRel := filepath.Base(roots.BinDir)
	versionsDirRel := binDirRel + "/versions"
	versionDirRel := versionsDirRel + "/" + version
	return instanceLayout{
		roots:          roots,
		version:        version,
		unitRel:        filepath.Base(roots.SystemdUnit),
		configDirRel:   configDirRel,
		configRel:      configDirRel + "/" + filepath.Base(roots.Config),
		stateDirRel:    stateDirRel,
		secretsRel:     stateDirRel + "/" + filepath.Base(roots.Secrets),
		instanceRel:    stateDirRel + "/" + filepath.Base(roots.Instance),
		manifestRel:    stateDirRel + "/" + filepath.Base(roots.Manifest),
		binDirRel:      binDirRel,
		versionsDirRel: versionsDirRel,
		versionDirRel:  versionDirRel,
		binaryRel:      versionDirRel + "/sing-box",
	}
}

// allManagedPaths returns every ManagedPath this layout touches, for
// dir_ids bootstrap (bootstrapDirIDs) — it needs only the path shape, not
// which of them exist yet.
func (l instanceLayout) allManagedPaths(roots *openRoots) []transaction.ManagedPath {
	return []transaction.ManagedPath{
		mpFor(roots, rootKeySystemd, l.unitRel),
		mpFor(roots, rootKeyEtc, l.configRel),
		mpFor(roots, rootKeyVarLib, l.secretsRel),
		mpFor(roots, rootKeyVarLib, l.instanceRel),
		mpFor(roots, rootKeyVarLib, l.manifestRel),
		mpFor(roots, rootKeyUsrLib, l.binaryRel),
	}
}

// dlDirPath/clientDirPath are the transaction area's internal dl/ and
// client/ subdirectories' real filesystem paths, needed only to hand an
// external command (sing-box) a usable path argument (spec §6/§9.3): exec
// is fundamentally string-path based (the child process itself resolves
// the path), so this is not a "bypass the Engine" access — nothing here
// mutates a managed path via a raw path string.
func dlDirPath(roots Roots, txnID string) string {
	return filepath.Join(filepath.Dir(roots.StateDir), txnDirName(roots), "dl")
}
func clientDirPath(roots Roots, txnID string) string {
	return filepath.Join(filepath.Dir(roots.StateDir), txnDirName(roots), "client")
}

func mustDerivePublicKey(privateKeyB64 string) string {
	pub, err := DerivePublicKey(privateKeyB64)
	if err != nil {
		// Install/Reinstall only ever call this with a key this same
		// process just generated (or, for reinstall, already validated by
		// the manifest/instance-state check that got it here) — a failure
		// here means the identity itself is corrupt, which Show reports
		// as an ordinary error instead of panicking.
		return ""
	}
	return pub
}

// --- manifest construction / registered-version handling ---

type versionRecord struct {
	version string
	binHash string
}

// buildManifest assembles spec §5.2's installed manifest. Every version
// directory and binary the instance keeps (current, plus the retained
// previous one) is registered — purge/uninstall and the two-version cleanup
// rely on registration ("只删除manifest登记过的版本目录", §6).
func buildManifest(env *Env, uid, gid uint32, unitBytes, configBytes []byte, cur versionRecord, prev *versionRecord) (Manifest, []byte, error) {
	r := env.Roots
	entries := []ManifestEntry{
		fileEntry(r.SystemdUnit, 0644, uid, gid, hashHex(unitBytes)),
		dirEntry(r.ConfigDir, 0700, uid, gid),
		fileEntry(r.Config, 0600, uid, gid, hashHex(configBytes)),
		dirEntry(r.StateDir, 0700, uid, gid),
		dynamicEntry(r.Secrets, 0600, uid, gid),
		dynamicEntry(r.Instance, 0600, uid, gid),
		dirEntry(r.BinDir, 0755, uid, gid),
		dirEntry(filepath.Join(r.BinDir, "versions"), 0755, uid, gid),
	}
	recs := []versionRecord{cur}
	previous := ""
	if prev != nil && prev.version != "" && prev.version != cur.version {
		recs = append(recs, *prev)
		previous = prev.version
	}
	for _, v := range recs {
		entries = append(entries,
			dirEntry(filepath.Join(r.BinDir, "versions", v.version), 0755, uid, gid),
			fileEntry(filepath.Join(r.BinDir, "versions", v.version, "sing-box"), 0755, uid, gid, v.binHash))
	}
	m := Manifest{Schema: manifestSchema, State: ManifestStateInstalled, SingboxCurrent: cur.version, SingboxPrevious: previous, Entries: entries}
	data, err := json.MarshalIndent(m, "", "  ")
	return m, data, err
}

func manifestEntryFor(m Manifest, path string) (ManifestEntry, bool) {
	for _, e := range m.Entries {
		if e.Path == path {
			return e, true
		}
	}
	return ManifestEntry{}, false
}

func versionBinaryPath(r Roots, version string) string {
	return filepath.Join(r.BinDir, "versions", version, "sing-box")
}

// registeredBinHash returns the sha256 the manifest registers for version's
// private binary.
func registeredBinHash(env *Env, m Manifest, version string) (string, bool) {
	e, ok := manifestEntryFor(m, versionBinaryPath(env.Roots, version))
	if !ok || e.SHA256 == "" {
		return "", false
	}
	return e.SHA256, true
}

// --- Show (spec §8.3) ---

// Show implements spec §8.3: read-only (only env.FS.ReadFile is ever
// called — no write, no transaction, no implicit migration), the public
// key always freshly derived from the stored private key. The caller is
// expected to already hold L3 (spec: "show只取L3"); Show itself does not
// touch any lock.
func Show(ctx context.Context, env *Env) Result {
	state := DetectInstanceState(env.FS, env.Roots)
	switch state.Status {
	case StatusInstalled:
		return showInstalled(env)
	case StatusUninstalledKeepIdentity:
		return showUninstalled(env)
	default:
		return preTxnFail(fmt.Errorf("realitynode: instance not available for show (status=%v, reasons=%v)", state.Status, state.Reasons))
	}
}

func readSecretsAndInstance(env *Env) (SecretsFile, InstanceFile, error) {
	var secrets SecretsFile
	var inst InstanceFile
	secretsData, err := env.FS.ReadFile(env.Roots.Secrets)
	if err != nil {
		return secrets, inst, err
	}
	if err := json.Unmarshal(secretsData, &secrets); err != nil {
		return secrets, inst, err
	}
	instanceData, err := env.FS.ReadFile(env.Roots.Instance)
	if err != nil {
		return secrets, inst, err
	}
	if err := json.Unmarshal(instanceData, &inst); err != nil {
		return secrets, inst, err
	}
	return secrets, inst, nil
}

func showInstalled(env *Env) Result {
	secrets, inst, err := readSecretsAndInstance(env)
	if err != nil {
		return preTxnFail(err)
	}
	pub, err := DerivePublicKey(secrets.PrivateKey)
	if err != nil {
		return preTxnFail(fmt.Errorf("realitynode: derive public key: %w", err))
	}
	var warnings []string
	pinned := env.pinnedVersion()
	if manifestData, err := env.FS.ReadFile(env.Roots.Manifest); err == nil {
		var manifest Manifest
		if json.Unmarshal(manifestData, &manifest) == nil && manifest.SingboxCurrent != "" && manifest.SingboxCurrent != pinned {
			warnings = append(warnings, fmt.Sprintf(
				"this instance's sing-box version (%s) differs from what this proxyctl build expects (%s); run 'sudo proxyctl node service reinstall'",
				manifest.SingboxCurrent, pinned))
		}
	}
	return Result{
		Stdout: ShowInstalledOutput(RegisterParams{
			Server: inst.Server, ListenPort: inst.ListenPort, UUID: secrets.UUID,
			PublicKey: pub, ShortID: secrets.ShortID, SNI: inst.SNI, Name: inst.Name,
		}),
		Warnings: warnings,
	}
}

func showUninstalled(env *Env) Result {
	_, inst, err := readSecretsAndInstance(env)
	if err != nil {
		return preTxnFail(err)
	}
	return Result{Stdout: ShowUninstalledOutput(inst.Name)}
}
