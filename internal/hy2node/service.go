package hy2node

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	UnitName = "proxyctl-hy2.service"

	ExitOK             = 0
	ExitError          = 1
	ExitUsage          = 2
	ExitRuntime        = 3
	ExitRolledBack     = 4
	ExitRollbackFailed = 5
)

// Result is the uniform CLI-friendly outcome of Install/Reinstall/Uninstall/Show/Recover.
type Result struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// InstallPlan holds validated inputs for Install.
type InstallPlan struct {
	Params InstallParams
}

// ReinstallPlan holds optional version override inputs for Reinstall.
type ReinstallPlan struct {
	SingboxVersion string
	SingboxSHA256  string
}

// UninstallPlan holds options for Uninstall.
type UninstallPlan struct {
	Purge        bool
	ExportBackup string
}

// RecoverPlan holds options for Recover.
type RecoverPlan struct {
	Abandon bool
}

// Env bundles all injectable dependencies for hy2node lifecycle operations.
type Env struct {
	Roots Roots
	FS    StateFS

	TrustedOwnerUID int
	TrustedOwnerGID int

	Now             func() time.Time
	NewTxnID        func() string
	GOARCH          string
	ProxyctlVersion string

	LegacySingboxConfig string
	LegacySingboxUnit   string

	PinnedVersion       string
	PinnedSHA256ForArch func(goarch string) (string, bool)

	// DownloadSingbox downloads and extracts the private sing-box binary bytes
	// for (version, goarch, expectedSHA256). Production uses realitynode.DownloadAndExtract.
	DownloadSingbox func(ctx context.Context, version, goarch, expectedSHA256 string) ([]byte, error)

	Systemd   realitynode.SystemdFull
	UDPGate   func(activeState string, mainPID int, listenPort int, expectedBin string) error
	Selfcheck func(ctx context.Context, p SelfcheckParams) error

	PickSelfcheckPort func(exclude int) (int, error)
	RollbackBudget    time.Duration
	UDPReadyTimeout   time.Duration
	UDPReadyInterval  time.Duration
}

func (e *Env) fillDefaults() {
	if e.FS.ReadFile == nil {
		e.FS = OSStateFS()
	}
	if e.Now == nil {
		e.Now = time.Now
	}
	if e.NewTxnID == nil {
		e.NewTxnID = defaultNewTxnID
	}
	if e.GOARCH == "" {
		e.GOARCH = runtime.GOARCH
	}
	if e.ProxyctlVersion == "" {
		e.ProxyctlVersion = "v0.11.0"
	}
	if e.PinnedVersion == "" {
		e.PinnedVersion = realitynode.SingboxVersion
	}
	if e.PinnedSHA256ForArch == nil {
		e.PinnedSHA256ForArch = realitynode.PinnedSHA256
	}
	if e.DownloadSingbox == nil {
		e.DownloadSingbox = prodDownloadSingbox
	}
	if e.UDPGate == nil {
		e.UDPGate = func(activeState string, mainPID int, listenPort int, expectedBin string) error {
			return VerifyUDPGate(activeState, mainPID, listenPort, expectedBin, UDPGateDeps{})
		}
	}
	if e.Selfcheck == nil {
		e.Selfcheck = RunSelfcheck
	}
	if e.PickSelfcheckPort == nil {
		e.PickSelfcheckPort = PickSelfcheckPort
	}
	if e.UDPReadyTimeout <= 0 {
		e.UDPReadyTimeout = 5 * time.Second
	}
	if e.UDPReadyInterval <= 0 {
		e.UDPReadyInterval = 100 * time.Millisecond
	}
}

func defaultNewTxnID() string {
	b := make([]byte, 8)
	_, _ = io.ReadFull(rand.Reader, b)
	return hex.EncodeToString(b)
}

func prodDownloadSingbox(ctx context.Context, version, goarch, expectedSHA256 string) ([]byte, error) {
	tmpDir, err := os.MkdirTemp("", "proxyctl-hy2-dl-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	dirFile, err := os.Open(tmpDir)
	if err != nil {
		return nil, err
	}
	defer dirFile.Close()
	if _, err := realitynode.DownloadSingbox(ctx, dirFile, realitynode.HTTPDownloader{}, goarch, version, expectedSHA256, nil); err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(tmpDir, "sing-box"))
}

func waitUDPGate(ctx context.Context, env *Env, listenPort int, binPath string) error {
	deadline := env.Now().Add(env.UDPReadyTimeout)
	gateCtx, cancel := context.WithTimeout(ctx, env.UDPReadyTimeout)
	defer cancel()
	var lastErr error
	for {
		if ctx.Err() != nil {
			return fmt.Errorf("UDP ownership gate cancelled: %w", ctx.Err())
		}
		if gateCtx.Err() != nil {
			if lastErr != nil {
				return fmt.Errorf("UDP ownership gate failed within %s: %w", env.UDPReadyTimeout, lastErr)
			}
			return fmt.Errorf("UDP ownership gate failed within %s: %w", env.UDPReadyTimeout, gateCtx.Err())
		}
		active, err := env.Systemd.ActiveState(gateCtx, UnitName)
		if err != nil {
			lastErr = fmt.Errorf("query ActiveState: %w", err)
		} else {
			pid, perr := env.Systemd.MainPID(gateCtx, UnitName)
			if perr != nil {
				lastErr = fmt.Errorf("query MainPID: %w", perr)
			} else if gerr := env.UDPGate(active, pid, listenPort, binPath); gerr == nil {
				if ctx.Err() != nil {
					return fmt.Errorf("UDP ownership gate cancelled: %w", ctx.Err())
				}
				if gateCtx.Err() != nil {
					return fmt.Errorf("UDP ownership gate timed out after %s: %w", env.UDPReadyTimeout, gateCtx.Err())
				}
				if !env.Now().Before(deadline) {
					return fmt.Errorf("UDP ownership gate exceeded deadline after %s", env.UDPReadyTimeout)
				}
				return nil
			} else {
				lastErr = gerr
			}
		}
		if ctx.Err() != nil {
			return fmt.Errorf("UDP ownership gate cancelled: %w (last: %v)", ctx.Err(), lastErr)
		}
		if gateCtx.Err() != nil || !env.Now().Before(deadline) {
			return fmt.Errorf("UDP ownership gate failed within %s: %w", env.UDPReadyTimeout, lastErr)
		}
		sleepDur := env.UDPReadyInterval
		if rem := deadline.Sub(env.Now()); rem < sleepDur {
			sleepDur = rem
		}
		timer := time.NewTimer(sleepDur)
		select {
		case <-gateCtx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return fmt.Errorf("UDP ownership gate cancelled: %w (last: %v)", ctx.Err(), lastErr)
			}
			return fmt.Errorf("UDP ownership gate failed within %s: %w", env.UDPReadyTimeout, lastErr)
		case <-timer.C:
		}
	}
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func outcomeExitCode(outcome transaction.Outcome, err error) int {
	if err != nil {
		return ExitRollbackFailed
	}
	switch outcome {
	case transaction.OutcomeCommitted:
		return ExitOK
	case transaction.OutcomeNoChange:
		return ExitError
	case transaction.OutcomeRolledBack:
		return ExitRolledBack
	default:
		return ExitRollbackFailed
	}
}

func buildInstalledManifest(r Roots, ver string, uid, gid int, unitData, cfgData, certData, keyData, binData []byte) ([]byte, error) {
	binPath := filepath.Join(r.BinDir, "versions", ver, "sing-box")
	man := Manifest{
		Schema:         manifestSchema,
		State:          ManifestStateInstalled,
		SingboxCurrent: ver,
		Entries: []ManifestEntry{
			{Path: r.SystemdUnit, Mode: 0644, UID: uid, GID: gid, SHA256: sha256Hex(unitData)},
			{Path: r.ConfigDir, Mode: 0700, UID: uid, GID: gid},
			{Path: r.Config, Mode: 0600, UID: uid, GID: gid, SHA256: sha256Hex(cfgData)},
			{Path: r.CertDir, Mode: 0700, UID: uid, GID: gid},
			{Path: r.Cert, Mode: 0644, UID: uid, GID: gid, SHA256: sha256Hex(certData)},
			{Path: r.Key, Mode: 0600, UID: uid, GID: gid, SHA256: sha256Hex(keyData)},
			{Path: r.StateDir, Mode: 0700, UID: uid, GID: gid},
			{Path: r.Secrets, Mode: 0600, UID: uid, GID: gid, Schema: dynamicFileSchema},
			{Path: r.Instance, Mode: 0600, UID: uid, GID: gid, Schema: dynamicFileSchema},
			{Path: r.BinDir, Mode: 0755, UID: uid, GID: gid},
			{Path: binPath, Mode: 0755, UID: uid, GID: gid, SHA256: sha256Hex(binData)},
		},
	}
	b, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func buildUninstalledManifest(r Roots, uid, gid int) ([]byte, error) {
	man := Manifest{
		Schema: manifestSchema,
		State:  ManifestStateUninstalled,
		Entries: []ManifestEntry{
			{Path: r.StateDir, Mode: 0700, UID: uid, GID: gid},
			{Path: r.Secrets, Mode: 0600, UID: uid, GID: gid, Schema: dynamicFileSchema},
			{Path: r.Instance, Mode: 0600, UID: uid, GID: gid, Schema: dynamicFileSchema},
		},
	}
	b, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Show inspects the Hysteria2 instance in read-only mode and prints its
// registration/management paste block to stdout.
func Show(ctx context.Context, env *Env) Result {
	env.fillDefaults()
	det := DetectInstanceState(env.FS, env.Roots)
	switch det.Status {
	case StatusInstalled:
		secBytes, err := env.FS.ReadFile(env.Roots.Secrets)
		if err != nil {
			return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: read secrets: %v\n", err)}
		}
		var sec SecretsFile
		if err := json.Unmarshal(secBytes, &sec); err != nil {
			return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: parse secrets: %v\n", err)}
		}
		instBytes, err := env.FS.ReadFile(env.Roots.Instance)
		if err != nil {
			return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: read instance: %v\n", err)}
		}
		var inst InstanceFile
		if err := json.Unmarshal(instBytes, &inst); err != nil {
			return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: parse instance: %v\n", err)}
		}
		return Result{
			ExitCode: ExitOK,
			Stdout: ShowInstalledOutput(RegisterParams{
				Server:       inst.Server,
				ListenPort:   inst.ListenPort,
				Password:     sec.Password,
				ObfsPassword: sec.ObfsPassword,
				SNI:          inst.SNI,
				Name:         inst.Name,
			}),
			Stderr: fmt.Sprintf("hysteria2 service: installed (name=%s port=%d sni=%s)\n", inst.Name, inst.ListenPort, inst.SNI),
		}
	case StatusUninstalledKeepIdentity:
		instBytes, err := env.FS.ReadFile(env.Roots.Instance)
		if err != nil {
			return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: read instance: %v\n", err)}
		}
		var inst InstanceFile
		if err := json.Unmarshal(instBytes, &inst); err != nil {
			return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: parse instance: %v\n", err)}
		}
		return Result{
			ExitCode: ExitOK,
			Stdout:   ShowKeepIdentityOutput(RegisterParams{Name: inst.Name}),
			Stderr:   fmt.Sprintf("hysteria2 service: uninstalled (identity preserved, name=%s)\n", inst.Name),
		}
	default:
		return Result{
			ExitCode: ExitError,
			Stderr:   fmt.Sprintf("error: hysteria2 service is %s (%s)\n", det.Status, strings.Join(det.Reasons, "; ")),
		}
	}
}
