package hy2node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"os"
	"path/filepath"
	"strings"
)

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
