package hy2node

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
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

// hy2PathResolver maps transaction Step.Target keys to ManagedPaths rooted at
// the four parent trusted roots (dirname of unit, configDir, stateDir, binDir).
type hy2PathResolver struct {
	roots map[string]*transaction.TrustedRoot
}

func openHy2Resolver(r Roots, ownerUID int) (*hy2PathResolver, func(), error) {
	parentDirs := map[string]string{
		"unitRoot":   filepath.Dir(r.SystemdUnit),
		"configRoot": filepath.Dir(r.ConfigDir),
		"stateRoot":  filepath.Dir(r.StateDir),
		"binRoot":    filepath.Dir(r.BinDir),
	}
	opened := make(map[string]*transaction.TrustedRoot, len(parentDirs))
	closeAll := func() {
		for _, tr := range opened {
			_ = tr.Close()
		}
	}
	for k, p := range parentDirs {
		if err := os.MkdirAll(p, 0755); err != nil {
			closeAll()
			return nil, nil, fmt.Errorf("ensure parent dir %s: %w", p, err)
		}
		tr, err := transaction.OpenTrustedRoot(p, ownerUID)
		if err != nil {
			closeAll()
			return nil, nil, fmt.Errorf("open trusted root %s: %w", p, err)
		}
		opened[k] = tr
	}
	return &hy2PathResolver{roots: opened}, closeAll, nil
}

func (res *hy2PathResolver) Resolve(target string) (transaction.ManagedPath, error) {
	parts := strings.Split(target, "/")
	if len(parts) < 2 {
		return transaction.ManagedPath{}, fmt.Errorf("invalid target key %q", target)
	}
	rootKey := parts[0]
	tr, ok := res.roots[rootKey]
	if !ok {
		return transaction.ManagedPath{}, fmt.Errorf("unknown root key %q in target %q", rootKey, target)
	}
	comps := parts[1 : len(parts)-1]
	leaf := parts[len(parts)-1]
	keys := make([]string, len(comps))
	for i := range comps {
		keys[i] = strings.Join(append([]string{rootKey}, comps[:i+1]...), "/")
	}
	return transaction.ManagedPath{
		Root:    tr,
		RootKey: rootKey,
		Comps:   comps,
		Keys:    keys,
		Leaf:    leaf,
	}, nil
}

func (res *hy2PathResolver) seedExistingDirs(j *transaction.Journal, r Roots, ver string) error {
	candidates := []struct {
		key  string
		path string
	}{
		{"configRoot/" + filepath.Base(r.ConfigDir), r.ConfigDir},
		{"configRoot/" + filepath.Base(r.ConfigDir) + "/" + filepath.Base(r.CertDir), r.CertDir},
		{"stateRoot/" + filepath.Base(r.StateDir), r.StateDir},
		{"binRoot/" + filepath.Base(r.BinDir), r.BinDir},
		{"binRoot/" + filepath.Base(r.BinDir) + "/versions", filepath.Join(r.BinDir, "versions")},
	}
	if entries, rerr := os.ReadDir(filepath.Join(r.BinDir, "versions")); rerr == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			vName := ent.Name()
			candidates = append(candidates, struct {
				key  string
				path string
			}{"binRoot/" + filepath.Base(r.BinDir) + "/versions/" + vName, filepath.Join(r.BinDir, "versions", vName)})
		}
	} else if ver != "" {
		candidates = append(candidates, struct {
			key  string
			path string
		}{"binRoot/" + filepath.Base(r.BinDir) + "/versions/" + ver, filepath.Join(r.BinDir, "versions", ver)})
	}
	for _, c := range candidates {
		f, err := os.Open(c.path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		id, ierr := transaction.CurrentIdentity(f)
		_ = f.Close()
		if ierr != nil {
			return ierr
		}
		j.DirIDs[c.key] = id
	}
	return nil
}

type hy2Txn struct {
	env      *Env
	txnRoot  *transaction.TrustedRoot
	resolver *hy2PathResolver
	closeRes func()
	store    *transaction.Store
	engine   *transaction.Engine
	snapDir  *os.File
	tombName string
	stepSeq  int
}

func beginHy2Txn(env *Env, op string, unitBefore transaction.UnitState, verBefore, verAfter string) (*hy2Txn, error) {
	txnParent := filepath.Dir(env.Roots.TxnDir)
	if err := os.MkdirAll(txnParent, 0755); err != nil {
		return nil, fmt.Errorf("ensure txn parent: %w", err)
	}
	txnRoot, err := transaction.OpenTrustedRoot(txnParent, env.TrustedOwnerUID)
	if err != nil {
		return nil, fmt.Errorf("open txn root: %w", err)
	}
	res, closeRes, err := openHy2Resolver(env.Roots, env.TrustedOwnerUID)
	if err != nil {
		_ = txnRoot.Close()
		return nil, err
	}
	txnID := env.NewTxnID()
	j := &transaction.Journal{
		Schema:               1,
		TxnID:                txnID,
		Op:                   op,
		ProxyctlVersion:      env.ProxyctlVersion,
		CreatedAt:            env.Now().UTC(),
		Phase:                transaction.PhaseRunning,
		SingboxVersionBefore: verBefore,
		SingboxVersionAfter:  verAfter,
		UnitStateBefore:      unitBefore,
		DirIDs:               map[string]transaction.DirIdentity{},
		RollbackSystemd:      transaction.RollbackSystemdNone,
		Steps:                []transaction.Step{},
	}
	if err := res.seedExistingDirs(j, env.Roots, verBefore); err != nil {
		closeRes()
		_ = txnRoot.Close()
		return nil, fmt.Errorf("seed dir identities: %w", err)
	}
	store, err := transaction.BeginTransaction(txnRoot, filepath.Base(env.Roots.TxnDir), j)
	if err != nil {
		closeRes()
		_ = txnRoot.Close()
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	snapPath := filepath.Join(env.Roots.TxnDir, "snap")
	if err := os.MkdirAll(snapPath, 0700); err != nil {
		_ = store.Close()
		closeRes()
		_ = txnRoot.Close()
		return nil, err
	}
	snapDir, err := os.Open(snapPath)
	if err != nil {
		_ = store.Close()
		closeRes()
		_ = txnRoot.Close()
		return nil, err
	}
	tombPrefix := strings.TrimSuffix(filepath.Base(env.Roots.TombstoneGlob), "*")
	return &hy2Txn{
		env:      env,
		txnRoot:  txnRoot,
		resolver: res,
		closeRes: closeRes,
		store:    store,
		engine:   transaction.NewEngine(store),
		snapDir:  snapDir,
		tombName: tombPrefix + txnID,
	}, nil
}

func (tx *hy2Txn) close() {
	if tx.snapDir != nil {
		_ = tx.snapDir.Close()
	}
	if tx.store != nil {
		_ = tx.store.Close()
	}
	if tx.closeRes != nil {
		tx.closeRes()
	}
	if tx.txnRoot != nil {
		_ = tx.txnRoot.Close()
	}
}

func (tx *hy2Txn) nextID(prefix string) string {
	tx.stepSeq++
	return fmt.Sprintf("%s-%02d", prefix, tx.stepSeq)
}

func (tx *hy2Txn) appendStep(step transaction.Step) error {
	next := tx.store.Journal().Clone()
	next.Steps = append(next.Steps, step)
	return tx.store.Update(next)
}

func (tx *hy2Txn) ensureDir(ctx context.Context, target string, mode uint32) error {
	mp, err := tx.resolver.Resolve(target)
	if err != nil {
		return err
	}
	live, _, err := tx.engine.LiveDirState(mp)
	if err != nil {
		return err
	}
	if live.Exists {
		return nil
	}
	id := tx.nextID("mkdir")
	step := transaction.Step{
		ID:     id,
		Kind:   transaction.KindMkdir,
		Target: target,
		Pre:    transaction.PathState{Exists: false},
		Post: transaction.PathState{
			Exists: true,
			Type:   transaction.PathTypeDir,
			Mode:   mode,
			UID:    uint32(tx.env.TrustedOwnerUID),
			GID:    uint32(tx.env.TrustedOwnerGID),
		},
		Status: transaction.StatusPending,
	}
	if err := tx.appendStep(step); err != nil {
		return err
	}
	f, err := tx.engine.Mkdir(ctx, id, mp)
	if err != nil {
		return err
	}
	if f != nil {
		_ = f.Close()
	}
	return nil
}

func (tx *hy2Txn) writeFile(ctx context.Context, target string, data []byte, mode uint32) error {
	mp, err := tx.resolver.Resolve(target)
	if err != nil {
		return err
	}
	live, err := tx.engine.LiveFileState(mp, true, false)
	if err != nil {
		return err
	}
	if live.Exists {
		// Snapshot existing file before overwriting so rollback can restore it byte-for-byte.
		snapID := tx.nextID("snap")
		snapTmp := transaction.TempName(tx.store.Journal().TxnID, tx.stepSeq)
		snapStep := transaction.Step{
			ID:     snapID,
			Kind:   transaction.KindSnapshot,
			Target: target,
			Pre:    live,
			Post:   live,
			Status: transaction.StatusPending,
			Temps:  []string{snapTmp},
		}
		if err := tx.appendStep(snapStep); err != nil {
			return err
		}
		if err := tx.engine.Snapshot(ctx, snapID, mp, tx.snapDir, snapTmp); err != nil {
			return err
		}
	}
	id := tx.nextID("write")
	tmpName := transaction.TempName(tx.store.Journal().TxnID, tx.stepSeq)
	sum := sha256.Sum256(data)
	step := transaction.Step{
		ID:     id,
		Kind:   transaction.KindWriteFile,
		Target: target,
		Pre:    live,
		Post: transaction.PathState{
			Exists: true,
			Type:   transaction.PathTypeFile,
			Size:   int64(len(data)),
			Mode:   mode,
			UID:    uint32(tx.env.TrustedOwnerUID),
			GID:    uint32(tx.env.TrustedOwnerGID),
			SHA256: hex.EncodeToString(sum[:]),
		},
		Status: transaction.StatusPending,
		Temps:  []string{tmpName},
	}
	if err := tx.appendStep(step); err != nil {
		return err
	}
	return tx.engine.WriteFile(ctx, id, mp, tmpName, data)
}

func (tx *hy2Txn) removeFileIfExists(ctx context.Context, target string) error {
	mp, err := tx.resolver.Resolve(target)
	if err != nil {
		return err
	}
	live, err := tx.engine.LiveFileState(mp, true, false)
	if err != nil {
		return err
	}
	if !live.Exists {
		return nil
	}
	snapID := tx.nextID("snap")
	snapTmp := transaction.TempName(tx.store.Journal().TxnID, tx.stepSeq)
	if err := tx.appendStep(transaction.Step{
		ID:     snapID,
		Kind:   transaction.KindSnapshot,
		Target: target,
		Pre:    live,
		Post:   live,
		Status: transaction.StatusPending,
		Temps:  []string{snapTmp},
	}); err != nil {
		return err
	}
	if err := tx.engine.Snapshot(ctx, snapID, mp, tx.snapDir, snapTmp); err != nil {
		return err
	}
	id := tx.nextID("rm")
	if err := tx.appendStep(transaction.Step{
		ID:     id,
		Kind:   transaction.KindRemoveFile,
		Target: target,
		Pre:    live,
		Post:   transaction.PathState{Exists: false},
		Status: transaction.StatusPending,
	}); err != nil {
		return err
	}
	return tx.engine.RemoveFile(ctx, id, mp)
}

func (tx *hy2Txn) removeDirIfExists(ctx context.Context, target string) error {
	mp, err := tx.resolver.Resolve(target)
	if err != nil {
		return err
	}
	live, _, err := tx.engine.LiveDirState(mp)
	if err != nil {
		return err
	}
	if !live.Exists {
		return nil
	}
	id := tx.nextID("rmdir")
	if err := tx.appendStep(transaction.Step{
		ID:     id,
		Kind:   transaction.KindRemoveDir,
		Target: target,
		Pre:    live,
		Post:   transaction.PathState{Exists: false},
		Status: transaction.StatusPending,
	}); err != nil {
		return err
	}
	return tx.engine.RemoveDir(ctx, id, mp)
}

func (tx *hy2Txn) finish(ctx context.Context, committed bool, gate transaction.Gate) (transaction.Outcome, error) {
	if committed {
		next := tx.store.Journal().Clone()
		next.Phase = transaction.PhaseCommitted
		if err := tx.store.Update(next); err != nil {
			return transaction.OutcomeRolledBack, err
		}
	}
	rec := &transaction.Recoverer{
		Engine:         tx.engine,
		Root:           tx.txnRoot,
		TombstoneName:  tx.tombName,
		Resolve:        tx.resolver,
		SnapDir:        tx.snapDir,
		Systemd:        tx.env.Systemd,
		Gate:           gate,
		RollbackBudget: tx.env.RollbackBudget,
	}
	if ctx.Err() != nil {
		return rec.RecoverDetached(ctx)
	}
	return rec.Recover(ctx)
}

func readHy2UnitStateBefore(ctx context.Context, sd realitynode.SystemdFull, fallback transaction.UnitState) (transaction.UnitState, error) {
	if sd == nil {
		return fallback, nil
	}
	loaded, err := sd.LoadState(ctx, UnitName)
	if err != nil {
		return transaction.UnitState{}, fmt.Errorf("query systemd LoadState for %s: %w", UnitName, err)
	}
	if !loaded {
		return transaction.UnitState{LoadState: "not-found", UnitFileState: "", ActiveState: "inactive"}, nil
	}
	ufs, err := sd.UnitFileState(ctx, UnitName)
	if err != nil {
		return transaction.UnitState{}, fmt.Errorf("query systemd UnitFileState for %s: %w", UnitName, err)
	}
	act, err := sd.ActiveState(ctx, UnitName)
	if err != nil {
		return transaction.UnitState{}, fmt.Errorf("query systemd ActiveState for %s: %w", UnitName, err)
	}
	if act == "" {
		act = "inactive"
	}
	return transaction.UnitState{
		LoadState:     "loaded",
		UnitFileState: ufs,
		ActiveState:   act,
	}, nil
}

func (tx *hy2Txn) setStepStatus(id string, status transaction.StepStatus) error {
	j := tx.store.Journal().Clone()
	for i := range j.Steps {
		if j.Steps[i].ID == id {
			j.Steps[i].Status = status
			return tx.store.Update(j)
		}
	}
	return fmt.Errorf("step %q not found in journal", id)
}

func (tx *hy2Txn) completeSystemdReloadStep(id string, postUFS string) error {
	j := tx.store.Journal().Clone()
	for i := range j.Steps {
		if j.Steps[i].ID == id {
			j.Steps[i].Post = transaction.PathState{UnitFileState: postUFS}
			j.Steps[i].Status = transaction.StatusDone
			return tx.store.Update(j)
		}
	}
	return fmt.Errorf("step %q not found in journal", id)
}

func (tx *hy2Txn) runSystemdDaemonReload(ctx context.Context, target, preUFS string, sd realitynode.SystemdFull) (string, error) {
	id := tx.nextID("systemd-daemon-reload")
	if err := tx.appendStep(transaction.Step{
		ID:     id,
		Kind:   transaction.KindSystemdDaemonReload,
		Target: target,
		Pre:    transaction.PathState{UnitFileState: preUFS},
		Post:   transaction.PathState{UnitFileState: preUFS},
		Status: transaction.StatusPending,
	}); err != nil {
		return preUFS, err
	}
	if err := tx.setStepStatus(id, transaction.StatusStarted); err != nil {
		return preUFS, err
	}
	if err := sd.DaemonReload(ctx); err != nil {
		return preUFS, err
	}
	liveUFS, err := sd.UnitFileState(ctx, UnitName)
	if err != nil {
		return preUFS, fmt.Errorf("query UnitFileState after daemon-reload: %w", err)
	}
	if err := tx.completeSystemdReloadStep(id, liveUFS); err != nil {
		return liveUFS, err
	}
	return liveUFS, nil
}

func (tx *hy2Txn) runSystemdStep(
	ctx context.Context,
	label string,
	kind transaction.StepKind,
	target string,
	pre, post transaction.PathState,
	fn func(context.Context) error,
) error {
	id := tx.nextID(label)
	if err := tx.appendStep(transaction.Step{
		ID:     id,
		Kind:   kind,
		Target: target,
		Pre:    pre,
		Post:   post,
		Status: transaction.StatusPending,
	}); err != nil {
		return err
	}
	if err := tx.setStepStatus(id, transaction.StatusStarted); err != nil {
		return err
	}
	if err := fn(ctx); err != nil {
		return err
	}
	return tx.setStepStatus(id, transaction.StatusDone)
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

// Install performs a transactional first-time installation of standalone Hysteria2 (§6).
func Install(ctx context.Context, env *Env, plan InstallPlan) Result {
	env.fillDefaults()
	if err := CheckNoLegacySingbox(env.FS.Stat, env.LegacySingboxConfig, env.LegacySingboxUnit); err != nil {
		return Result{ExitCode: ExitError, Stderr: "error: " + err.Error() + "\n"}
	}
	if err := ValidateInstallParams(plan.Params); err != nil {
		return Result{ExitCode: ExitUsage, Stderr: "error: " + err.Error() + "\n"}
	}
	det := DetectInstanceState(env.FS, env.Roots)
	if det.Status != StatusNotInstalled {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: cannot install Hysteria2 in state %s (%s)\n", det.Status, strings.Join(det.Reasons, "; "))}
	}

	ver := env.PinnedVersion
	sha, ok := env.PinnedSHA256ForArch(env.GOARCH)
	if !ok {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: unsupported architecture %q\n", env.GOARCH)}
	}
	binData, err := env.DownloadSingbox(ctx, ver, env.GOARCH, sha)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: download sing-box %s: %v\n", ver, err)}
	}

	id, err := GenerateIdentity()
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	certPair, err := GenerateSelfSignedCert(plan.Params.SNI, env.Now())
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	scPort, err := env.PickSelfcheckPort(plan.Params.Port)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}

	cfgData, err := RenderServerConfig(ServerConfigParams{
		ListenPort:    plan.Params.Port,
		Password:      id.Password,
		ObfsPassword:  id.ObfsPassword,
		CertPath:      env.Roots.Cert,
		KeyPath:       env.Roots.Key,
		SelfcheckPort: scPort,
	})
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	unitData, err := RenderSystemdUnit(env.Roots, ver)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	secData, _ := json.MarshalIndent(SecretsFile{Schema: dynamicFileSchema, Password: id.Password, ObfsPassword: id.ObfsPassword}, "", "  ")
	secData = append(secData, '\n')
	instData, _ := json.MarshalIndent(InstanceFile{
		Schema:        dynamicFileSchema,
		Name:          plan.Params.Name,
		Server:        plan.Params.Server,
		ListenPort:    plan.Params.Port,
		SNI:           plan.Params.SNI,
		SelfcheckPort: scPort,
	}, "", "  ")
	instData = append(instData, '\n')
	manData, err := buildInstalledManifest(env.Roots, ver, env.TrustedOwnerUID, env.TrustedOwnerGID, unitData, cfgData, certPair.CertPEM, certPair.KeyPEM, binData)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}

	tx, err := beginHy2Txn(env, "install", transaction.UnitState{LoadState: "not-found", ActiveState: "inactive"}, "", ver)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	defer tx.close()

	r := env.Roots
	cfgBase := filepath.Base(r.ConfigDir)
	certBase := filepath.Base(r.CertDir)
	stateBase := filepath.Base(r.StateDir)
	binBase := filepath.Base(r.BinDir)

	apply := func() error {
		if err := tx.ensureDir(ctx, "configRoot/"+cfgBase, 0700); err != nil {
			return err
		}
		if err := tx.ensureDir(ctx, "configRoot/"+cfgBase+"/"+certBase, 0700); err != nil {
			return err
		}
		if err := tx.ensureDir(ctx, "stateRoot/"+stateBase, 0700); err != nil {
			return err
		}
		if err := tx.ensureDir(ctx, "binRoot/"+binBase, 0755); err != nil {
			return err
		}
		if err := tx.ensureDir(ctx, "binRoot/"+binBase+"/versions", 0755); err != nil {
			return err
		}
		if err := tx.ensureDir(ctx, "binRoot/"+binBase+"/versions/"+ver, 0755); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "configRoot/"+cfgBase+"/"+certBase+"/"+filepath.Base(r.Cert), certPair.CertPEM, 0644); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "configRoot/"+cfgBase+"/"+certBase+"/"+filepath.Base(r.Key), certPair.KeyPEM, 0600); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "configRoot/"+cfgBase+"/"+filepath.Base(r.Config), cfgData, 0600); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "binRoot/"+binBase+"/versions/"+ver+"/sing-box", binData, 0755); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "unitRoot/"+filepath.Base(r.SystemdUnit), unitData, 0644); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "stateRoot/"+stateBase+"/"+filepath.Base(r.Secrets), secData, 0600); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "stateRoot/"+stateBase+"/"+filepath.Base(r.Instance), instData, 0600); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "stateRoot/"+stateBase+"/"+filepath.Base(r.Manifest), manData, 0600); err != nil {
			return err
		}

		if env.Systemd != nil {
			uKey := "systemd/" + UnitName
			postReloadUFS, err := tx.runSystemdDaemonReload(ctx, uKey, "", env.Systemd)
			if err != nil {
				return fmt.Errorf("systemd daemon-reload: %w", err)
			}
			preEnableState := transaction.PathState{UnitFileState: postReloadUFS}
			enabledState := transaction.PathState{UnitFileState: "enabled"}
			if err := tx.runSystemdStep(ctx, "systemd-enable", transaction.KindSystemdEnable, uKey, preEnableState, enabledState,
				func(c context.Context) error { return env.Systemd.SetUnitFileState(c, UnitName, "enabled") }); err != nil {
				return fmt.Errorf("systemd enable: %w", err)
			}
			if err := tx.runSystemdStep(ctx, "systemd-start", transaction.KindSystemdStart, uKey, enabledState, enabledState,
				func(c context.Context) error { return env.Systemd.Start(c, UnitName) }); err != nil {
				return fmt.Errorf("systemd start: %w", err)
			}
			binPath := filepath.Join(r.BinDir, "versions", ver, "sing-box")
			if err := waitUDPGate(ctx, env, plan.Params.Port, binPath); err != nil {
				return err
			}
		}

		binPath := filepath.Join(r.BinDir, "versions", ver, "sing-box")
		if err := env.Selfcheck(ctx, SelfcheckParams{
			SingboxBin:    binPath,
			ListenPort:    plan.Params.Port,
			Password:      id.Password,
			ObfsPassword:  id.ObfsPassword,
			SNI:           plan.Params.SNI,
			SelfcheckPort: scPort,
			Timeout:       15 * time.Second,
		}); err != nil {
			return fmt.Errorf("local selfcheck failed: %w", err)
		}
		return nil
	}

	if err := apply(); err != nil {
		outcome, recErr := tx.finish(ctx, false, nil)
		code := outcomeExitCode(outcome, recErr)
		return Result{
			ExitCode: code,
			Stderr:   fmt.Sprintf("error: install failed: %v (recovery=%v err=%v)\n", err, outcome, recErr),
		}
	}

	if _, err := tx.finish(ctx, true, nil); err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: finalize install transaction: %v\n", err)}
	}
	return Result{
		ExitCode: ExitOK,
		Stdout: InstallOutput(RegisterParams{
			Server:       plan.Params.Server,
			ListenPort:   plan.Params.Port,
			Password:     id.Password,
			ObfsPassword: id.ObfsPassword,
			SNI:          plan.Params.SNI,
			Name:         plan.Params.Name,
		}),
	}
}

// Reinstall re-applies or upgrades standalone Hysteria2 from Installed or
// UninstalledKeepIdentity, preserving secrets and renewing self-signed certs
// in-transaction when needed (§6.2).
func Reinstall(ctx context.Context, env *Env, plan ReinstallPlan) Result {
	env.fillDefaults()
	if err := CheckNoLegacySingbox(env.FS.Stat, env.LegacySingboxConfig, env.LegacySingboxUnit); err != nil {
		return Result{ExitCode: ExitError, Stderr: "error: " + err.Error() + "\n"}
	}
	det := detectInstanceStateAllowBrokenCerts(env.FS, env.Roots)
	if det.Status != StatusInstalled && det.Status != StatusUninstalledKeepIdentity {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: cannot reinstall Hysteria2 in state %s\n", det.Status)}
	}
	fromKeepIdentity := det.Status == StatusUninstalledKeepIdentity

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
	manBytes, _ := env.FS.ReadFile(env.Roots.Manifest)
	var oldMan Manifest
	_ = json.Unmarshal(manBytes, &oldMan)

	ver := env.PinnedVersion
	sha, ok := env.PinnedSHA256ForArch(env.GOARCH)
	if plan.SingboxVersion != "" {
		ver = plan.SingboxVersion
		sha = plan.SingboxSHA256
		ok = sha != ""
	}
	if !ok {
		return Result{ExitCode: ExitError, Stderr: "error: missing sing-box sha256 for target version\n"}
	}
	binData, err := env.DownloadSingbox(ctx, ver, env.GOARCH, sha)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: download sing-box %s: %v\n", ver, err)}
	}

	// Check whether certificate needs renewal (missing, mismatched, or <30d left).
	existingCert, _ := env.FS.ReadFile(env.Roots.Cert)
	existingKey, _ := env.FS.ReadFile(env.Roots.Key)
	certPEM, keyPEM := existingCert, existingKey
	if renew, _ := CertNeedsRenewal(existingCert, existingKey, inst.SNI, env.Now()); renew {
		pair, cerr := GenerateSelfSignedCert(inst.SNI, env.Now())
		if cerr != nil {
			return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: renew cert: %v\n", cerr)}
		}
		certPEM, keyPEM = pair.CertPEM, pair.KeyPEM
	}

	cfgData, err := RenderServerConfig(ServerConfigParams{
		ListenPort:    inst.ListenPort,
		Password:      sec.Password,
		ObfsPassword:  sec.ObfsPassword,
		CertPath:      env.Roots.Cert,
		KeyPath:       env.Roots.Key,
		SelfcheckPort: inst.SelfcheckPort,
	})
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	unitData, err := RenderSystemdUnit(env.Roots, ver)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	manData, err := buildInstalledManifest(env.Roots, ver, env.TrustedOwnerUID, env.TrustedOwnerGID, unitData, cfgData, certPEM, keyPEM, binData)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}

	fallbackUnit := transaction.UnitState{LoadState: "loaded", UnitFileState: "enabled", ActiveState: "active"}
	if fromKeepIdentity {
		fallbackUnit = transaction.UnitState{LoadState: "not-found", ActiveState: "inactive"}
	}
	unitBefore, err := readHy2UnitStateBefore(ctx, env.Systemd, fallbackUnit)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	tx, err := beginHy2Txn(env, "reinstall", unitBefore, oldMan.SingboxCurrent, ver)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	defer tx.close()

	r := env.Roots
	cfgBase := filepath.Base(r.ConfigDir)
	certBase := filepath.Base(r.CertDir)
	stateBase := filepath.Base(r.StateDir)
	binBase := filepath.Base(r.BinDir)

	apply := func() error {
		if err := tx.ensureDir(ctx, "configRoot/"+cfgBase, 0700); err != nil {
			return err
		}
		if err := tx.ensureDir(ctx, "configRoot/"+cfgBase+"/"+certBase, 0700); err != nil {
			return err
		}
		if err := tx.ensureDir(ctx, "binRoot/"+binBase, 0755); err != nil {
			return err
		}
		if err := tx.ensureDir(ctx, "binRoot/"+binBase+"/versions", 0755); err != nil {
			return err
		}
		if err := tx.ensureDir(ctx, "binRoot/"+binBase+"/versions/"+ver, 0755); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "configRoot/"+cfgBase+"/"+certBase+"/"+filepath.Base(r.Cert), certPEM, 0644); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "configRoot/"+cfgBase+"/"+certBase+"/"+filepath.Base(r.Key), keyPEM, 0600); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "configRoot/"+cfgBase+"/"+filepath.Base(r.Config), cfgData, 0600); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "binRoot/"+binBase+"/versions/"+ver+"/sing-box", binData, 0755); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "unitRoot/"+filepath.Base(r.SystemdUnit), unitData, 0644); err != nil {
			return err
		}
		if err := tx.writeFile(ctx, "stateRoot/"+stateBase+"/"+filepath.Base(r.Manifest), manData, 0600); err != nil {
			return err
		}
		if env.Systemd != nil {
			uKey := "systemd/" + UnitName
			postReloadUFS, err := tx.runSystemdDaemonReload(ctx, uKey, unitBefore.UnitFileState, env.Systemd)
			if err != nil {
				return fmt.Errorf("systemd daemon-reload: %w", err)
			}
			preEnableState := transaction.PathState{UnitFileState: postReloadUFS}
			enabledState := transaction.PathState{UnitFileState: "enabled"}
			if err := tx.runSystemdStep(ctx, "systemd-enable", transaction.KindSystemdEnable, uKey, preEnableState, enabledState,
				func(c context.Context) error { return env.Systemd.SetUnitFileState(c, UnitName, "enabled") }); err != nil {
				return fmt.Errorf("systemd enable: %w", err)
			}
			if fromKeepIdentity {
				if err := tx.runSystemdStep(ctx, "systemd-start", transaction.KindSystemdStart, uKey, enabledState, enabledState,
					func(c context.Context) error { return env.Systemd.Start(c, UnitName) }); err != nil {
					return fmt.Errorf("systemd start: %w", err)
				}
			} else {
				if err := tx.runSystemdStep(ctx, "systemd-restart", transaction.KindSystemdRestart, uKey, enabledState, enabledState,
					func(c context.Context) error { return env.Systemd.Restart(c, UnitName) }); err != nil {
					return fmt.Errorf("systemd restart: %w", err)
				}
			}
			binPath := filepath.Join(r.BinDir, "versions", ver, "sing-box")
			if err := waitUDPGate(ctx, env, inst.ListenPort, binPath); err != nil {
				return err
			}
		}
		binPath := filepath.Join(r.BinDir, "versions", ver, "sing-box")
		return env.Selfcheck(ctx, SelfcheckParams{
			SingboxBin:    binPath,
			ListenPort:    inst.ListenPort,
			Password:      sec.Password,
			ObfsPassword:  sec.ObfsPassword,
			SNI:           inst.SNI,
			SelfcheckPort: inst.SelfcheckPort,
			Timeout:       15 * time.Second,
		})
	}

	if err := apply(); err != nil {
		outcome, recErr := tx.finish(ctx, false, nil)
		code := outcomeExitCode(outcome, recErr)
		return Result{
			ExitCode: code,
			Stderr:   fmt.Sprintf("error: reinstall failed: %v (recovery=%v err=%v)\n", err, outcome, recErr),
		}
	}
	if _, err := tx.finish(ctx, true, nil); err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: finalize reinstall: %v\n", err)}
	}

	reg := RegisterParams{
		Server:       inst.Server,
		ListenPort:   inst.ListenPort,
		Password:     sec.Password,
		ObfsPassword: sec.ObfsPassword,
		SNI:          inst.SNI,
		Name:         inst.Name,
	}
	if fromKeepIdentity {
		return Result{ExitCode: ExitOK, Stdout: ReinstallFromKeepIdentityOutput(reg)}
	}
	return Result{ExitCode: ExitOK, Stdout: ReinstallFromInstalledOutput(reg)}
}

// Uninstall removes the running Hysteria2 service (keep-identity by default,
// or full cleanup with --purge and optional --export-backup).
func checkHy2BinDirCleanForUninstall(binDir string) error {
	rootInfo, err := os.Lstat(binDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("lstat %s: %w", binDir, err)
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return fmt.Errorf("%s is a symlink or non-directory; inspect manually before uninstalling", binDir)
	}
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", binDir, err)
	}
	for _, e := range entries {
		info, lerr := os.Lstat(filepath.Join(binDir, e.Name()))
		if lerr != nil {
			return fmt.Errorf("lstat %s: %w", filepath.Join(binDir, e.Name()), lerr)
		}
		if e.Name() != "versions" || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("unexpected unmanaged entry %s inside %s; remove it before uninstalling", e.Name(), binDir)
		}
	}
	verDir := filepath.Join(binDir, "versions")
	verEntries, err := os.ReadDir(verDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("inspect %s: %w", verDir, err)
	}
	for _, ve := range verEntries {
		subDir := filepath.Join(verDir, ve.Name())
		vinfo, lerr := os.Lstat(subDir)
		if lerr != nil {
			return fmt.Errorf("lstat %s: %w", subDir, lerr)
		}
		if vinfo.Mode()&os.ModeSymlink != 0 || !vinfo.IsDir() {
			return fmt.Errorf("unexpected unmanaged entry %s inside %s; remove it before uninstalling", ve.Name(), verDir)
		}
		subEntries, serr := os.ReadDir(subDir)
		if serr != nil {
			return fmt.Errorf("inspect %s: %w", subDir, serr)
		}
		for _, se := range subEntries {
			leafPath := filepath.Join(subDir, se.Name())
			linfo, llerr := os.Lstat(leafPath)
			if llerr != nil {
				return fmt.Errorf("lstat %s: %w", leafPath, llerr)
			}
			if se.Name() != "sing-box" || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
				return fmt.Errorf("unexpected unmanaged entry %s inside %s; remove it before uninstalling", se.Name(), subDir)
			}
		}
	}
	return nil
}

func Uninstall(ctx context.Context, env *Env, plan UninstallPlan) Result {
	env.fillDefaults()
	det := DetectInstanceState(env.FS, env.Roots)
	if det.Status != StatusInstalled && !(plan.Purge && det.Status == StatusUninstalledKeepIdentity) {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: cannot uninstall Hysteria2 in state %s\n", det.Status)}
	}
	if plan.ExportBackup != "" && !plan.Purge {
		return Result{ExitCode: ExitUsage, Stderr: "error: --export-backup requires --purge\n"}
	}
	instBytes, err := env.FS.ReadFile(env.Roots.Instance)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: read instance: %v\n", err)}
	}
	var inst InstanceFile
	if err := json.Unmarshal(instBytes, &inst); err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: parse instance: %v\n", err)}
	}
	manBytes, _ := env.FS.ReadFile(env.Roots.Manifest)
	var oldMan Manifest
	_ = json.Unmarshal(manBytes, &oldMan)

	// Pre-flight checks MUST run before exporting backup or starting a transaction.
	if err := checkHy2BinDirCleanForUninstall(env.Roots.BinDir); err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	fallbackUnit := transaction.UnitState{LoadState: "not-found", ActiveState: "inactive"}
	if det.Status == StatusInstalled {
		fallbackUnit = transaction.UnitState{LoadState: "loaded", UnitFileState: "enabled", ActiveState: "active"}
	}
	unitBefore, err := readHy2UnitStateBefore(ctx, env.Systemd, fallbackUnit)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}

	if plan.ExportBackup != "" {
		if err := exportIdentityBackup(env.Roots, plan.ExportBackup); err != nil {
			return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: export backup: %v\n", err)}
		}
	}

	tx, err := beginHy2Txn(env, "uninstall", unitBefore, oldMan.SingboxCurrent, "")
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	defer tx.close()

	r := env.Roots
	cfgBase := filepath.Base(r.ConfigDir)
	certBase := filepath.Base(r.CertDir)
	stateBase := filepath.Base(r.StateDir)
	binBase := filepath.Base(r.BinDir)

	apply := func() error {
		uKey := "systemd/" + UnitName
		beforeState := transaction.PathState{UnitFileState: unitBefore.UnitFileState}
		disabledState := transaction.PathState{UnitFileState: "disabled"}
		goneState := transaction.PathState{UnitFileState: ""}
		if env.Systemd != nil && det.Status == StatusInstalled {
			if err := tx.runSystemdStep(ctx, "systemd-stop", transaction.KindSystemdStop, uKey, beforeState, beforeState,
				func(c context.Context) error { return env.Systemd.Stop(c, UnitName) }); err != nil {
				return fmt.Errorf("systemd stop: %w", err)
			}
			if err := tx.runSystemdStep(ctx, "systemd-disable", transaction.KindSystemdDisable, uKey, beforeState, disabledState,
				func(c context.Context) error { return env.Systemd.SetUnitFileState(c, UnitName, "disabled") }); err != nil {
				return fmt.Errorf("systemd disable: %w", err)
			}
		}
		if err := tx.removeFileIfExists(ctx, "unitRoot/"+filepath.Base(r.SystemdUnit)); err != nil {
			return err
		}
		if env.Systemd != nil && det.Status == StatusInstalled {
			if err := tx.runSystemdStep(ctx, "systemd-daemon-reload", transaction.KindSystemdDaemonReload, uKey, disabledState, goneState, env.Systemd.DaemonReload); err != nil {
				return fmt.Errorf("systemd daemon-reload: %w", err)
			}
		}
		if err := tx.removeFileIfExists(ctx, "configRoot/"+cfgBase+"/"+filepath.Base(r.Config)); err != nil {
			return err
		}
		if err := tx.removeFileIfExists(ctx, "configRoot/"+cfgBase+"/"+certBase+"/"+filepath.Base(r.Cert)); err != nil {
			return err
		}
		if err := tx.removeFileIfExists(ctx, "configRoot/"+cfgBase+"/"+certBase+"/"+filepath.Base(r.Key)); err != nil {
			return err
		}
		if err := tx.removeDirIfExists(ctx, "configRoot/"+cfgBase+"/"+certBase); err != nil {
			return err
		}
		if err := tx.removeDirIfExists(ctx, "configRoot/"+cfgBase); err != nil {
			return err
		}
		// Remove all managed sing-box version directories under <BinDir>/versions/
		// (including singbox_previous retained by cross-version Reinstall).
		versionsDir := filepath.Join(r.BinDir, "versions")
		if entries, rerr := os.ReadDir(versionsDir); rerr == nil {
			for _, ent := range entries {
				if !ent.IsDir() {
					continue
				}
				vName := ent.Name()
				if err := tx.removeFileIfExists(ctx, "binRoot/"+binBase+"/versions/"+vName+"/sing-box"); err != nil {
					return err
				}
				if err := tx.removeDirIfExists(ctx, "binRoot/"+binBase+"/versions/"+vName); err != nil {
					return err
				}
			}
		} else if !os.IsNotExist(rerr) {
			return fmt.Errorf("list sing-box versions dir: %w", rerr)
		}
		if err := tx.removeDirIfExists(ctx, "binRoot/"+binBase+"/versions"); err != nil {
			return err
		}
		if err := tx.removeDirIfExists(ctx, "binRoot/"+binBase); err != nil {
			return err
		}

		if plan.Purge {
			if err := tx.removeFileIfExists(ctx, "stateRoot/"+stateBase+"/"+filepath.Base(r.Manifest)); err != nil {
				return err
			}
			if err := tx.removeFileIfExists(ctx, "stateRoot/"+stateBase+"/"+filepath.Base(r.Instance)); err != nil {
				return err
			}
			if err := tx.removeFileIfExists(ctx, "stateRoot/"+stateBase+"/"+filepath.Base(r.Secrets)); err != nil {
				return err
			}
			if err := tx.removeDirIfExists(ctx, "stateRoot/"+stateBase); err != nil {
				return err
			}
		} else {
			unMan, err := buildUninstalledManifest(r, env.TrustedOwnerUID, env.TrustedOwnerGID)
			if err != nil {
				return err
			}
			if err := tx.writeFile(ctx, "stateRoot/"+stateBase+"/"+filepath.Base(r.Manifest), unMan, 0600); err != nil {
				return err
			}
		}
		return nil
	}

	if err := apply(); err != nil {
		outcome, recErr := tx.finish(ctx, false, nil)
		return Result{
			ExitCode: outcomeExitCode(outcome, recErr),
			Stderr:   fmt.Sprintf("error: uninstall failed: %v (recovery=%v err=%v)\n", err, outcome, recErr),
		}
	}
	if _, err := tx.finish(ctx, true, nil); err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: finalize uninstall: %v\n", err)}
	}
	if plan.Purge {
		return Result{ExitCode: ExitOK, Stdout: UninstallPurgeOutput(inst.Name)}
	}
	return Result{ExitCode: ExitOK, Stdout: UninstallKeepIdentityOutput(inst.Name)}
}

func exportIdentityBackup(r Roots, outPath string) error {
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, src := range []struct {
		name string
		path string
	}{
		{"secrets.json", r.Secrets},
		{"instance.json", r.Instance},
		{"manifest.json", r.Manifest},
	} {
		data, err := os.ReadFile(src.path)
		if err != nil {
			_ = tw.Close()
			_ = gz.Close()
			_ = f.Close()
			_ = os.Remove(outPath)
			return err
		}
		hdr := &tar.Header{Name: src.name, Mode: 0600, Size: int64(len(data))}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = tw.Close()
			_ = gz.Close()
			_ = f.Close()
			_ = os.Remove(outPath)
			return err
		}
		if _, err := tw.Write(data); err != nil {
			_ = tw.Close()
			_ = gz.Close()
			_ = f.Close()
			_ = os.Remove(outPath)
			return err
		}
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		_ = f.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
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

// Recover completes or abandons an unfinished Hysteria2 transaction.
func Recover(ctx context.Context, env *Env, plan RecoverPlan) Result {
	env.fillDefaults()
	det := DetectInstanceState(env.FS, env.Roots)
	if det.Status != StatusUnfinishedTxn {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: no unfinished hysteria2 transaction to recover (current state: %s)\n", det.Status)}
	}

	txnParent := filepath.Dir(env.Roots.TxnDir)
	txnRoot, err := transaction.OpenTrustedRoot(txnParent, env.TrustedOwnerUID)
	if err != nil {
		return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: open txn root: %v\n", err)}
	}
	defer txnRoot.Close()

	// Clean up any tombstones first.
	if matches, gerr := env.FS.Glob(env.Roots.TombstoneGlob); gerr == nil {
		for _, m := range matches {
			if derr := transaction.DeleteTombstone(txnRoot, filepath.Base(m)); derr != nil {
				return Result{ExitCode: ExitRollbackFailed, Stderr: fmt.Sprintf("error: delete tombstone %s: %v\n", m, derr)}
			}
		}
	}

	txnInfo, lerr := env.FS.lstat(env.Roots.TxnDir)
	if os.IsNotExist(lerr) {
		return Result{ExitCode: ExitOK, Stderr: "recovered hysteria2 tombstones\n"}
	}
	if lerr != nil {
		return Result{ExitCode: ExitRollbackFailed, Stderr: fmt.Sprintf("error: lstat txn dir %s: %v\n", env.Roots.TxnDir, lerr)}
	}
	if txnInfo.Mode()&os.ModeSymlink != 0 || !txnInfo.IsDir() {
		return Result{ExitCode: ExitRollbackFailed, Stderr: fmt.Sprintf("error: transaction path %s is a symlink or non-directory; inspect manually\n", env.Roots.TxnDir)}
	}

	store, err := transaction.OpenTransaction(txnRoot, filepath.Base(env.Roots.TxnDir))
	if err != nil {
		if rerr := transaction.RecoverEmptyTransactionArea(txnRoot, filepath.Base(env.Roots.TxnDir)); rerr == nil {
			return Result{ExitCode: ExitOK, Stderr: "cleaned empty hysteria2 transaction area\n"}
		}
		return Result{ExitCode: ExitRollbackFailed, Stderr: fmt.Sprintf("error: open transaction: %v\n", err)}
	}
	defer store.Close()

	res, closeRes, err := openHy2Resolver(env.Roots, env.TrustedOwnerUID)
	if err != nil {
		return Result{ExitCode: ExitRollbackFailed, Stderr: fmt.Sprintf("error: %v\n", err)}
	}
	defer closeRes()

	var snapDir *os.File
	if f, oerr := os.Open(filepath.Join(env.Roots.TxnDir, "snap")); oerr == nil {
		snapDir = f
		defer snapDir.Close()
	}

	tombPrefix := strings.TrimSuffix(filepath.Base(env.Roots.TombstoneGlob), "*")
	rec := &transaction.Recoverer{
		Engine:         transaction.NewEngine(store),
		Root:           txnRoot,
		TombstoneName:  tombPrefix + store.Journal().TxnID,
		Resolve:        res,
		SnapDir:        snapDir,
		Systemd:        env.Systemd,
		RollbackBudget: env.RollbackBudget,
	}
	var outcome transaction.Outcome
	if plan.Abandon {
		outcome, err = rec.Abandon(ctx)
	} else {
		outcome, err = rec.Recover(ctx)
	}
	if err != nil {
		if plan.Abandon && errors.Is(err, transaction.ErrAbandonNotEligible) {
			return Result{ExitCode: ExitError, Stderr: fmt.Sprintf("error: cannot abandon transaction: %v\n", err)}
		}
		return Result{ExitCode: ExitRollbackFailed, Stderr: fmt.Sprintf("error: recover failed (txn=%s): %v\n", env.Roots.TxnDir, err)}
	}
	if after := DetectInstanceState(env.FS, env.Roots); after.Status == StatusUnfinishedTxn {
		return Result{ExitCode: ExitRollbackFailed, Stderr: fmt.Sprintf("error: recover completed with outcome=%v but unfinished transaction remains at %s\n", outcome, env.Roots.TxnDir)}
	}
	return Result{ExitCode: ExitOK, Stderr: fmt.Sprintf("hysteria2 transaction recovered (outcome=%v)\n", outcome)}
}
