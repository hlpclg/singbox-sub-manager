package realitynode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// --- trusted roots and path resolution ---

const (
	rootKeyEtc     = "etc"
	rootKeyVarLib  = "var_lib"
	rootKeyUsrLib  = "usr_local_lib"
	rootKeySystemd = "systemd"
)

type openRoots struct {
	etc, varLib, usrLib, systemd *transaction.TrustedRoot
}

func (o *openRoots) closeAll() {
	for _, r := range []*transaction.TrustedRoot{o.etc, o.varLib, o.usrLib, o.systemd} {
		if r != nil {
			r.Close()
		}
	}
}

func (o *openRoots) byKey(key string) *transaction.TrustedRoot {
	switch key {
	case rootKeyEtc:
		return o.etc
	case rootKeyVarLib:
		return o.varLib
	case rootKeyUsrLib:
		return o.usrLib
	case rootKeySystemd:
		return o.systemd
	default:
		return nil
	}
}

func openAllRoots(roots Roots, wantOwner int) (*openRoots, error) {
	etcPath := filepath.Dir(roots.ConfigDir)
	varLibPath := filepath.Dir(roots.StateDir)
	usrLibPath := filepath.Dir(roots.BinDir)
	systemdPath := filepath.Dir(roots.SystemdUnit)

	var o openRoots
	var err error
	if o.etc, err = transaction.OpenTrustedRoot(etcPath, wantOwner); err != nil {
		return nil, fmt.Errorf("open trusted root %s: %w", etcPath, err)
	}
	if o.varLib, err = transaction.OpenTrustedRoot(varLibPath, wantOwner); err != nil {
		o.closeAll()
		return nil, fmt.Errorf("open trusted root %s: %w", varLibPath, err)
	}
	if o.usrLib, err = transaction.OpenTrustedRoot(usrLibPath, wantOwner); err != nil {
		o.closeAll()
		return nil, fmt.Errorf("open trusted root %s: %w", usrLibPath, err)
	}
	if o.systemd, err = transaction.OpenTrustedRoot(systemdPath, wantOwner); err != nil {
		o.closeAll()
		return nil, fmt.Errorf("open trusted root %s: %w", systemdPath, err)
	}
	return &o, nil
}

// pathResolver maps a journal target key ("<rootKey>/<comp1>/.../<leaf>")
// to a transaction.ManagedPath, resolved against openRoots — the same key
// shape as every other v0.10 PathResolver (see recResolver in
// internal/transaction's own tests).
type pathResolver struct{ roots *openRoots }

func (p pathResolver) Resolve(target string) (transaction.ManagedPath, error) {
	parts := strings.Split(target, "/")
	if len(parts) < 2 {
		return transaction.ManagedPath{}, fmt.Errorf("realitynode: malformed target %q", target)
	}
	root := p.roots.byKey(parts[0])
	if root == nil {
		return transaction.ManagedPath{}, fmt.Errorf("realitynode: unknown root key %q in target %q", parts[0], target)
	}
	comps := append([]string(nil), parts[1:len(parts)-1]...)
	leaf := parts[len(parts)-1]
	keys := make([]string, len(comps))
	cur := parts[0]
	for i, c := range comps {
		cur = cur + "/" + c
		keys[i] = cur
	}
	return transaction.ManagedPath{Root: root, RootKey: parts[0], Comps: comps, Keys: keys, Leaf: leaf}, nil
}

func mpFor(roots *openRoots, rootKey, relPath string) transaction.ManagedPath {
	parts := strings.Split(relPath, "/")
	comps := parts[:len(parts)-1]
	leaf := parts[len(parts)-1]
	keys := make([]string, len(comps))
	cur := rootKey
	for i, c := range comps {
		cur = cur + "/" + c
		keys[i] = cur
	}
	return transaction.ManagedPath{Root: roots.byKey(rootKey), RootKey: rootKey, Comps: append([]string(nil), comps...), Keys: keys, Leaf: leaf}
}

// probeIdentity is the one-time, pre-transaction bootstrap read that seeds
// Journal.DirIDs for an ancestor directory that may already exist (spec
// §7.1: "事务开始时...为每个受管路径的每一级祖先目录登记当前身份；当时不
// 存在的目录登记为不存在"). It is deliberately the only place in this
// file that inspects a path by string rather than through the Engine's own
// dir_ids-verified resolution: dir_ids's very first value has nothing
// prior to compare against, by construction (this measurement *is* the
// baseline). Every subsequent read or mutation of the same directory
// during the transaction goes through the Engine, which re-verifies this
// recorded identity from scratch (via O_NOFOLLOW dirfd resolution,
// spec §7.1) immediately before acting — so a symlink swap or directory
// replacement between this probe and the transaction's actual use of the
// path is still caught as tampering (ErrAncestorMismatch / ErrTampered),
// exactly the same "尽力检测,不承诺阻断" boundary spec §7.1 documents for
// the general ancestor-replacement race.
func probeIdentity(path string, wantOwner int) (transaction.DirIdentity, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return transaction.DirIdentity{Exists: false}, nil
		}
		return transaction.DirIdentity{}, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return transaction.DirIdentity{}, fmt.Errorf("realitynode: %s is a symbolic link", path)
	}
	if !fi.IsDir() {
		return transaction.DirIdentity{}, fmt.Errorf("realitynode: %s is not a directory", path)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return transaction.DirIdentity{}, fmt.Errorf("realitynode: cannot read owner/identity of %s", path)
	}
	if int(st.Uid) != wantOwner {
		return transaction.DirIdentity{}, fmt.Errorf("realitynode: %s is owned by uid %d, want %d", path, st.Uid, wantOwner)
	}
	if st.Mode&(syscall.S_IWGRP|syscall.S_IWOTH) != 0 {
		return transaction.DirIdentity{}, fmt.Errorf("realitynode: %s is writable by group or other", path)
	}
	return transaction.DirIdentity{Exists: true, Dev: uint64(st.Dev), Ino: uint64(st.Ino)}, nil
}

// bootstrapDirIDs computes probeIdentity for every ancestor level of every
// mp in mps (deduplicated), returning the map ready to seed a fresh
// Journal.DirIDs.
func bootstrapDirIDs(roots Roots, mps []transaction.ManagedPath, wantOwner int) (map[string]transaction.DirIdentity, error) {
	etcPath := filepath.Dir(roots.ConfigDir)
	varLibPath := filepath.Dir(roots.StateDir)
	usrLibPath := filepath.Dir(roots.BinDir)
	systemdPath := filepath.Dir(roots.SystemdUnit)
	base := func(rootKey string) string {
		switch rootKey {
		case rootKeyEtc:
			return etcPath
		case rootKeyVarLib:
			return varLibPath
		case rootKeyUsrLib:
			return usrLibPath
		case rootKeySystemd:
			return systemdPath
		}
		return ""
	}

	out := map[string]transaction.DirIdentity{}
	for _, mp := range mps {
		for i := range mp.Comps {
			key := mp.Keys[i]
			if _, ok := out[key]; ok {
				continue
			}
			full := filepath.Join(append([]string{base(mp.RootKey)}, mp.Comps[:i+1]...)...)
			id, err := probeIdentity(full, wantOwner)
			if err != nil {
				return nil, err
			}
			out[key] = id
		}
	}
	return out, nil
}

// --- temp name sequencing ---

// seq is a monotonically increasing counter the service lifecycle uses to name every
// temp file it registers (spec §7.3's fixed ".proxyctl-txn-<txn_id>-<seq>"
// format via transaction.TempName), scoped to a single operation.
type seq struct {
	txnID string
	n     int
}

func (s *seq) next() string {
	s.n++
	return transaction.TempName(s.txnID, s.n)
}

// --- shared plan/execution state ---

// planner holds everything Install/Reinstall need while incrementally
// building and executing the journal: the open Store/Engine (sharing one
// underlying journal, spec's "先登记后执行"), the resolver, the open
// trusted roots, and a temp-name sequence. Every append*/do* method
// persists the journal via store.Update *before* invoking the Engine, so a
// crash between the two always leaves the step at worst "pending" (safe:
// nothing was attempted) rather than executed-but-unregistered.
type planner struct {
	env    *Env
	store  *transaction.Store
	engine *transaction.Engine
	roots  *openRoots
	seq    seq
	// snapDir is the transaction area's own snap/ directory, opened lazily
	// (only reinstall's doOverwriteFile needs it — fresh install never
	// overwrites an existing managed path).
	snapDir *os.File
}

func (p *planner) journal() *transaction.Journal { return p.store.Journal() }

// appendStep persists a new pending step onto the journal's tail.
func (p *planner) appendStep(s transaction.Step) error {
	next := p.journal().Clone()
	next.Steps = append(next.Steps, s)
	return p.store.Update(next)
}

// appendSteps persists several new pending steps in one journal update.
func (p *planner) appendSteps(steps ...transaction.Step) error {
	next := p.journal().Clone()
	next.Steps = append(next.Steps, steps...)
	return p.store.Update(next)
}

// markSystemdStarted/markSystemdDone transition a systemd_* step directly
// via the Store (the Engine has no public method for systemd kinds — spec
// §7.2's systemd rows have no multi-phase syscall sequence of their own to
// drive: the real systemd call itself is this step's only "primitive").
func (p *planner) markSystemdStarted(id string) error {
	next := p.journal().Clone()
	for i := range next.Steps {
		if next.Steps[i].ID == id {
			next.Steps[i].Status = transaction.StatusStarted
		}
	}
	return p.store.Update(next)
}

func (p *planner) markSystemdDone(id string) error {
	next := p.journal().Clone()
	for i := range next.Steps {
		if next.Steps[i].ID == id {
			next.Steps[i].Status = transaction.StatusDone
		}
	}
	return p.store.Update(next)
}

// runSystemdStep appends a pending systemd_* step, marks it started,
// invokes call (the real systemd operation), then marks it done — spec
// §7.2's systemd rows have no multi-phase syscall sequence of their own:
// the real call itself is the step's only primitive.
func (p *planner) runSystemdStep(ctx context.Context, id string, kind transaction.StepKind, target string, pre, post transaction.PathState, call func(context.Context) error) error {
	if err := p.appendStep(transaction.Step{ID: id, Kind: kind, Target: target, Pre: pre, Post: post, Status: transaction.StatusPending}); err != nil {
		return err
	}
	if err := lifecycleHook("reg:" + id); err != nil {
		return err
	}
	if err := p.markSystemdStarted(id); err != nil {
		return err
	}
	if err := lifecycleHook("started:" + id); err != nil {
		return err
	}
	if err := call(ctx); err != nil {
		return err
	}
	if err := lifecycleHook("called:" + id); err != nil {
		return err
	}
	if err := p.markSystemdDone(id); err != nil {
		return err
	}
	return lifecycleHook("done:" + id)
}

// doMkdir appends then executes a mkdir step, returning its open dir fd
// (caller closes).
func (p *planner) doMkdir(ctx context.Context, id, rootKey, relPath string, mode os.FileMode, uid, gid uint32, preExists bool) (*os.File, error) {
	mp := mpFor(p.roots, rootKey, relPath)
	pre := transaction.PathState{Exists: false}
	if preExists {
		pre = transaction.PathState{Exists: true, Type: transaction.PathTypeDir}
	}
	post := transaction.PathState{Exists: true, Type: transaction.PathTypeDir, Mode: uint32(mode.Perm()), UID: uid, GID: gid}
	if err := p.appendStep(transaction.Step{ID: id, Kind: transaction.KindMkdir, Target: mp.TargetKey(), Pre: pre, Post: post, Status: transaction.StatusPending}); err != nil {
		return nil, err
	}
	if err := lifecycleHook("reg:" + id); err != nil {
		return nil, err
	}
	f, err := p.engine.Mkdir(ctx, id, mp)
	if err != nil {
		return f, err
	}
	if err := lifecycleHook("done:" + id); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// doWriteFile appends then executes a write_file step for fresh content
// (pre: does not exist).
// doWriteFile appends then executes a write_file step. When dynamic is
// true, the target is a dynamic-state file (secrets.json/instance.json,
// spec §5.2): Post identifies content by schema name (via
// dynamicSchemaDetector, installed as the Engine's SchemaDetector) instead
// of a content hash. Otherwise Post carries data's sha256.
func (p *planner) doWriteFile(ctx context.Context, id, rootKey, relPath string, data []byte, mode os.FileMode, uid, gid uint32, preState transaction.PathState, dynamic bool) error {
	mp := mpFor(p.roots, rootKey, relPath)
	post := transaction.PathState{Exists: true, Type: transaction.PathTypeFile, Size: int64(len(data)), Mode: uint32(mode.Perm()), UID: uid, GID: gid}
	if dynamic {
		schemaName, err := dynamicSchemaDetector(mp.TargetKey(), data)
		if err != nil {
			return fmt.Errorf("realitynode: internal: generated dynamic-state file does not self-detect: %w", err)
		}
		post.Schema = schemaName
	} else {
		post.SHA256 = hashHex(data)
	}
	tmp := p.seq.next()
	if err := p.appendStep(transaction.Step{ID: id, Kind: transaction.KindWriteFile, Target: mp.TargetKey(), Pre: preState, Post: post, Status: transaction.StatusPending, Temps: []string{tmp}}); err != nil {
		return err
	}
	if err := lifecycleHook("reg:" + id); err != nil {
		return err
	}
	if err := p.engine.WriteFile(ctx, id, mp, tmp, data); err != nil {
		return err
	}
	return lifecycleHook("done:" + id)
}

// dynamicSchemaDetector is the Engine.SchemaDetector installed for every
// v0.10 instance transaction: it parses a dynamic-state file's top-level
// {"schema": N} field (spec §5.2) and returns a schema name that also
// encodes which file it is (via target's own leaf name), so secrets.json
// and instance.json — which happen to share the same schema number — can
// never compare equal to each other by accident.
func dynamicSchemaDetector(target string, data []byte) (string, error) {
	var probe struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return "", err
	}
	if probe.Schema != dynamicFileSchema {
		return "", fmt.Errorf("unknown dynamic-state schema %d", probe.Schema)
	}
	leaf := target
	if idx := strings.LastIndexByte(target, '/'); idx >= 0 {
		leaf = target[idx+1:]
	}
	return fmt.Sprintf("schema%d:%s", probe.Schema, leaf), nil
}

func notExist() transaction.PathState { return transaction.PathState{Exists: false} }

// --- systemd unit name ---

const unitName = "proxyctl-reality.service"

// unitStateTargetKey is the Target key systemd_* steps use — deliberately
// a different key namespace ("systemd_state/...") from the unit *file's*
// own write_file/remove_file target (e.g. rootKeySystemd + "/..."):
// journal.Validate's per-target chain check (validatePathChains) groups
// every step sharing one Target string, regardless of Kind, and requires
// strict Post==Pre equality along that chain — a systemd_enable/disable
// step's PathState carries only UnitFileState (every other field left
// zero, per journal.go's own PathState.UnitFileState doc comment) and
// would therefore never validly chain onto the unit file's own content-
// bearing write_file/remove_file Post. Recovery never resolves a
// systemd-kind step's Target through PathResolver (see recovery.go's
// isSystemdKind()-gated skips before every Resolve call); it only ever
// extracts the bare unit name from it via systemdUnitFor's "text after
// the last '/'", which this key format also satisfies.
func unitStateTargetKey(roots Roots) string {
	return "systemd_state/" + filepath.Base(roots.SystemdUnit)
}

// --- recovery-time gate/systemd plumbing shared by Install/Reinstall ---

func gateFor(env *Env, listenPort int, configPath string, binaryPath func() string) transaction.Gate {
	return BuildGate(GateConfig{
		Systemd:      env.Systemd,
		Unit:         unitName,
		ListenPort:   listenPort,
		ConfigPath:   configPath,
		BinaryPath:   binaryPath,
		Proc:         env.Proc,
		Runner:       env.Runner,
		Clock:        env.Clock,
		PollBudget:   env.GatePollBudget,
		PollInterval: env.GatePollInterval,
	})
}

// finish is the single exit path every lifecycle operation in this package
// uses once a transaction has begun, success or failure: it always runs
// through RecoverDetached, never Recover with the caller's own ctx. A
// SIGINT/SIGTERM that arrives mid-rollback (or mid-committed-cleanup) must
// not be able to interrupt it (spec §13.3: once a managed path was
// modified the rollback runs under an independent 120s context, and a
// committed transaction only ever moves forward), and using the detached
// context unconditionally — rather than only when ctx is already done at
// the moment finish is called — closes the window where ctx is still live
// on entry and gets cancelled a moment later, inside the recovery.
func finish(ctx context.Context, rec *transaction.Recoverer) (transaction.Outcome, error) {
	return rec.RecoverDetached(ctx)
}

// tombstoneName is this instance's fixed §7.6 tombstone naming: the
// TombstoneGlob's ".proxyctl-reality-txn.tomb-*" with the concrete txn id
// substituted for the trailing "*".
func tombstoneName(roots Roots, txnID string) string {
	base := filepath.Base(roots.TombstoneGlob) // ".proxyctl-reality-txn.tomb-*"
	return strings.TrimSuffix(base, "*") + txnID
}

func txnDirName(roots Roots) string { return filepath.Base(roots.TxnDir) }

// sortedCopy returns a sorted copy of ss, for deterministic output
// (address lists, manifest entries).
func sortedCopy(ss []string) []string {
	out := append([]string(nil), ss...)
	sort.Strings(out)
	return out
}

// --- transaction-area-internal (non-managed) helpers ---

// mkTxnSubdir creates and opens a plain subdirectory directly under the
// transaction area's own already-open directory (spec §7.3: "事务区内部
// ...不参与篡改判定"), for dl/ (spec §6) and client/ (spec §9.3's
// temporary client config).
func mkTxnSubdir(txnDir *os.File, name string, mode os.FileMode) (*os.File, error) {
	return mkTxnSubdirNamed(txnDir, name, name, mode)
}

// mkTxnSubdirNamed is mkTxnSubdir with an explicit os.File name. The
// temporary client's config directory (DataPathConfig.ClientConfigDir)
// must carry its *real* path as its Name(): selfcheck.go derives the
// `sing-box run -c <path>` argument from ClientConfigDir.Name(), and a bare
// relative "client" would resolve against the process's working directory
// instead of the transaction area.
func mkTxnSubdirNamed(txnDir *os.File, name, displayName string, mode os.FileMode) (*os.File, error) {
	if err := unix.Mkdirat(int(txnDir.Fd()), name, uint32(mode.Perm())); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, fmt.Errorf("realitynode: mkdir %s in transaction area: %w", name, err)
	}
	fd, err := unix.Openat(int(txnDir.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("realitynode: open %s in transaction area: %w", name, err)
	}
	return os.NewFile(uintptr(fd), displayName), nil
}

// writePlainFile writes data into a plain (non-managed) file directly
// under dir, e.g. the throwaway config copy §8.1 step 4's "sing-box check"
// runs against before any managed path exists yet.
func writePlainFile(dir *os.File, name string, data []byte, mode os.FileMode) (string, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_CREAT|unix.O_TRUNC|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(mode.Perm()))
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return "", err
	}
	return f.Name(), nil
}

func unitStateBeforeOf(loaded string, ufs, as string) transaction.UnitState {
	return transaction.UnitState{LoadState: loaded, UnitFileState: ufs, ActiveState: as}
}

func loadStateString(loaded bool) string {
	if loaded {
		return "loaded"
	}
	return "not-found"
}

func readUnitStateBefore(ctx context.Context, sysd SystemdFull) transaction.UnitState {
	loaded, _ := sysd.LoadState(ctx, unitName)
	ufs, _ := sysd.UnitFileState(ctx, unitName)
	as, _ := sysd.ActiveState(ctx, unitName)
	return unitStateBeforeOf(loadStateString(loaded), ufs, as)
}

// --- shared transaction wiring ---

// txn bundles everything Install/Reinstall need once a transaction has
// begun: the open trusted roots, the Store/Engine pair sharing one journal,
// the planner that registers-then-executes each step, and the Recoverer
// every exit path (success or failure) finishes through.
type txn struct {
	env        *Env
	roots      *openRoots
	store      *transaction.Store
	engine     *transaction.Engine
	p          *planner
	rec        *transaction.Recoverer
	unitBefore transaction.UnitState
	warnings   []string
	uid, gid   uint32
}

type beginOpts struct {
	op                          string
	versions                    []string // every version whose paths this operation touches, for dir_ids bootstrap
	versionBefore, versionAfter string
	recoveryGate                transaction.Gate
}

// managedPathsFor returns every ManagedPath the given versions' layouts
// touch, for dir_ids bootstrap.
func managedPathsFor(roots *openRoots, r Roots, versions []string) []transaction.ManagedPath {
	var out []transaction.ManagedPath
	for _, v := range versions {
		out = append(out, newInstanceLayout(r, v).allManagedPaths(roots)...)
	}
	return out
}

// beginTxn opens the trusted roots, seeds Journal.DirIDs, records the unit's
// pre-transaction state and starts the transaction (spec §7.1). Any error
// returned means no transaction area was left behind by *this* call's own
// successful steps — BeginTransaction's own mkdir/journal failure is the
// only place a partial area could remain, and it is the engine's to report.
func beginTxn(ctx context.Context, env *Env, o beginOpts) (*txn, error) {
	roots, err := openAllRoots(env.Roots, env.TrustedOwnerUID)
	if err != nil {
		return nil, err
	}
	dirIDs, err := bootstrapDirIDs(env.Roots, managedPathsFor(roots, env.Roots, o.versions), env.TrustedOwnerUID)
	if err != nil {
		roots.closeAll()
		return nil, err
	}
	unitBefore := readUnitStateBefore(ctx, env.Systemd)
	txnID := env.newTxnID()

	j := &transaction.Journal{
		Schema: transaction.CurrentSchema, TxnID: txnID, Op: o.op,
		ProxyctlVersion: env.ProxyctlVersion, CreatedAt: env.now(),
		Phase: transaction.PhaseRunning, UnitStateBefore: unitBefore, DirIDs: dirIDs,
		RollbackSystemd:      transaction.RollbackSystemdNone,
		SingboxVersionBefore: o.versionBefore, SingboxVersionAfter: o.versionAfter,
	}
	store, err := transaction.BeginTransaction(roots.varLib, txnDirName(env.Roots), j)
	if err != nil {
		roots.closeAll()
		return nil, err
	}
	engine := transaction.NewEngine(store)
	engine.SetSchemaDetector(dynamicSchemaDetector)
	t := &txn{
		env: env, roots: roots, store: store, engine: engine, unitBefore: unitBefore,
		uid: uint32(env.TrustedOwnerUID), gid: uint32(env.TrustedOwnerGID),
	}
	t.p = &planner{env: env, store: store, engine: engine, roots: roots, seq: seq{txnID: txnID}}
	t.rec = newInstanceRecoverer(env, roots, engine, txnID, nil, o.recoveryGate)
	return t, nil
}

// newInstanceRecoverer is the single constructor for the instance's
// transaction.Recoverer — the trusted-root layout (PathResolver), the §7.6
// tombstone name, snap/ directory, Systemd (Task 6's Systemctl in
// production) and the §9.2 rollback gate — shared by the forward paths
// (Install/Reinstall) and by OpenRecoverer, which Task 8's `service
// recover` reuses, so live rollback and later recovery cannot drift apart
// (G4: one recovery protocol).
func newInstanceRecoverer(env *Env, roots *openRoots, engine *transaction.Engine, txnID string, snapDir *os.File, gate transaction.Gate) *transaction.Recoverer {
	return &transaction.Recoverer{
		Engine: engine, Root: roots.varLib, TombstoneName: tombstoneName(env.Roots, txnID),
		Resolve: pathResolver{roots: roots}, SnapDir: snapDir, Systemd: env.Systemd, Gate: gate,
		RollbackBudget: env.RollbackBudget,
	}
}

// OpenRecoverer opens the instance's leftover transaction area (its
// journal.json must exist) and returns a Recoverer wired exactly like the
// one the forward paths use. The rollback gate targets the pre-transaction
// version recorded in the journal (SingboxVersionBefore; a fresh install
// has none and its gate is never consulted, since the unit was not active
// before). closeFn releases the trusted roots, transaction directory and
// snap/ handle and must always be called.
func OpenRecoverer(env *Env) (rec *transaction.Recoverer, closeFn func(), err error) {
	roots, err := openAllRoots(env.Roots, env.TrustedOwnerUID)
	if err != nil {
		return nil, nil, err
	}
	store, err := transaction.OpenTransaction(roots.varLib, txnDirName(env.Roots))
	if err != nil {
		roots.closeAll()
		return nil, nil, err
	}
	engine := transaction.NewEngine(store)
	engine.SetSchemaDetector(dynamicSchemaDetector)
	var snap *os.File
	if fd, oerr := unix.Openat(int(store.Dir().Fd()), "snap", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0); oerr == nil {
		snap = os.NewFile(uintptr(fd), "snap")
	}
	j := store.Journal()
	version := j.SingboxVersionBefore
	if version == "" {
		version = j.SingboxVersionAfter
	}
	listenPort := 0
	if _, inst, rerr := readSecretsAndInstance(env); rerr == nil {
		listenPort = inst.ListenPort
	}
	gate := gateFor(env, listenPort, env.Roots.Config, func() string { return versionBinaryPath(env.Roots, version) })
	rec = newInstanceRecoverer(env, roots, engine, j.TxnID, snap, gate)
	return rec, func() {
		if snap != nil {
			snap.Close()
		}
		store.Close()
		roots.closeAll()
	}, nil
}

func (t *txn) close() {
	if t.p.snapDir != nil {
		t.p.snapDir.Close()
	}
	t.store.Close()
	t.roots.closeAll()
}

// openSnapDir creates the transaction area's snap/ directory (reinstall
// only). Failing here is a failure *after* BeginTransaction, so callers
// route it through wrapUp, never preTxnFail (which would leave the
// transaction area behind).
func (t *txn) openSnapDir() error {
	if err := lifecycleHook("mkdir-snap"); err != nil {
		return err
	}
	d, err := mkTxnSubdir(t.store.Dir(), "snap", 0700)
	if err != nil {
		return err
	}
	t.p.snapDir = d
	t.rec.SnapDir = d
	return nil
}

// wrapUp finishes the transaction after a failure at any point after
// BeginTransaction, always via RecoverDetached (see finish). Recover's own
// Outcome decides the result — nothing modified yet -> OutcomeNoChange
// (exit 1), modified -> rolled back (exit 4) — and a Recover that cannot
// confirm recovery is reported as Err with the transaction area path
// (exit 5, never 1: exit 1 is reserved for "no managed path modified").
func (t *txn) wrapUp(ctx context.Context, cause error) Result {
	_ = lifecycleHook("wrapup")
	outcome, ferr := finish(ctx, t.rec)
	if ferr != nil {
		return Result{
			Err:      fmt.Errorf("realitynode: transaction could not be confirmed recovered (cause: %v): %w", cause, ferr),
			Cause:    cause,
			TxnDir:   t.env.Roots.TxnDir,
			Warnings: t.warnings,
		}
	}
	r := Result{Outcome: outcome, HasOutcome: true, Cause: cause, Warnings: t.warnings}
	if outcome == transaction.OutcomeNoChange {
		r.PreTransaction = true
		r.Err = cause
		if r.Err == nil {
			r.Err = errors.New("realitynode: operation did not complete")
		}
	}
	return r
}

// commit persists phase=committed and finishes forward (cleanup + txn area
// deletion). Any failure before the flip is durable goes through wrapUp
// (rollback); after the flip only forward cleanup remains, regardless of
// cancellation (finish never uses the caller's ctx).
func (t *txn) commit(ctx context.Context) Result {
	if err := lifecycleHook("before-commit"); err != nil {
		return t.wrapUp(ctx, err)
	}
	committed := t.store.Journal().Clone()
	committed.Phase = transaction.PhaseCommitted
	if err := t.store.Update(committed); err != nil {
		return t.wrapUp(ctx, fmt.Errorf("commit: %w", err))
	}
	_ = lifecycleHook("after-commit-flip") // committed: nothing may abort forward cleanup
	outcome, ferr := finish(ctx, t.rec)
	if ferr != nil {
		return Result{
			Err:      fmt.Errorf("realitynode: committed transaction cleanup did not finish: %w", ferr),
			TxnDir:   t.env.Roots.TxnDir,
			Warnings: t.warnings,
		}
	}
	return Result{Outcome: outcome, HasOutcome: true, Warnings: t.warnings}
}

type serviceStart struct {
	restart                   bool
	listenPort, selfcheckPort int
	sni, uuid, privateKey     string
	shortID                   string
	clientBinary              string // the installed private sing-box (spec §9.3)
	gate                      transaction.Gate
}

// startAndVerify runs spec §8.1 step 6-7 / §8.2: daemon-reload, enable,
// start (install) or restart (reinstall), the §9.2 gate, then §9.3-9.4.
// daemon-reload and start/restart never change UnitFileState (Pre==Post);
// enable carries the change, keeping the shared chain's Sk.Post==S(k+1).Pre.
func (t *txn) startAndVerify(ctx context.Context, s serviceStart) error {
	env := t.env
	uKey := unitStateTargetKey(env.Roots)
	beforeState := transaction.PathState{UnitFileState: t.unitBefore.UnitFileState}
	enabledState := transaction.PathState{UnitFileState: "enabled"}
	if err := t.p.runSystemdStep(ctx, "systemd-daemon-reload", transaction.KindSystemdDaemonReload, uKey, beforeState, beforeState, env.Systemd.DaemonReload); err != nil {
		return err
	}
	if err := t.p.runSystemdStep(ctx, "systemd-enable", transaction.KindSystemdEnable, uKey, beforeState, enabledState,
		func(c context.Context) error { return env.Systemd.SetUnitFileState(c, unitName, "enabled") }); err != nil {
		return err
	}
	if s.restart {
		if err := t.p.runSystemdStep(ctx, "systemd-restart", transaction.KindSystemdRestart, uKey, enabledState, enabledState,
			func(c context.Context) error { return env.Systemd.Restart(c, unitName) }); err != nil {
			return err
		}
	} else {
		if err := t.p.runSystemdStep(ctx, "systemd-start", transaction.KindSystemdStart, uKey, enabledState, enabledState,
			func(c context.Context) error { return env.Systemd.Start(c, unitName) }); err != nil {
			return err
		}
	}

	if err := s.gate(ctx); err != nil {
		return fmt.Errorf("post-start gate check: %w", err)
	}
	if err := lifecycleHook("gate-passed"); err != nil {
		return err
	}

	clientDir, err := mkTxnSubdirNamed(t.store.Dir(), "client", clientDirPath(env.Roots, ""), 0700)
	if err != nil {
		return err
	}
	defer clientDir.Close()
	dp := env.DataPath
	dp.ListenPort = s.listenPort
	dp.SelfcheckPort = s.selfcheckPort
	dp.SNI = s.sni
	dp.UUID = s.uuid
	dp.PrivateKey = s.privateKey
	dp.ShortID = s.shortID
	dp.ClientBinaryPath = s.clientBinary
	dp.ClientConfigDir = clientDir
	dp.ClientConfigName = "client.json"
	if dp.DestDialer == nil {
		dp.DestDialer = env.TLSDialer
	}
	if dp.NewTimeout == nil {
		dp.NewTimeout = env.NewTimeout
	}
	sc := RunSelfcheck(ctx, dp)
	switch sc.Category {
	case CategoryLocalService, CategoryProtocol:
		return fmt.Errorf("selfcheck failed (%v): %w", sc.Category, sc.Err)
	}
	if sc.EgressCategory == CategoryEgress {
		t.warnings = append(t.warnings, "egress probe failed (warning only): "+sc.EgressWarn)
	}
	return lifecycleHook("selfcheck-passed")
}

// registerVersionCleanup appends pending remove_file/remove_dir steps for a
// superseded version (spec §6: "最多保留两个版本"; cleaned as a committed-
// phase forward step). Only a version the *manifest* registers is ever
// deleted, and each step's Pre is built from the manifest's registered
// mode/owner/sha256 — never from whatever is on disk — so a directory or
// binary whose content, mode or owner has drifted from the manifest makes
// the Engine's pre-state check refuse the removal instead of deleting it.
// Live state is consulted only for the one field the manifest does not
// record (size), and a live/manifest mismatch is reported here, before
// commit, rather than silently adopted.
func (p *planner) registerVersionCleanup(old Manifest, version string) (registered bool, err error) {
	binPath := versionBinaryPath(p.env.Roots, version)
	dirPath := filepath.Dir(binPath)
	binEntry, okB := manifestEntryFor(old, binPath)
	dirEntry, okD := manifestEntryFor(old, dirPath)
	if !okB || !okD || binEntry.SHA256 == "" {
		return false, nil
	}
	rel := func(abs string) string {
		r, _ := filepath.Rel(p.env.Roots.BinDir, abs)
		return filepath.Base(p.env.Roots.BinDir) + "/" + filepath.ToSlash(r)
	}
	binMP := mpFor(p.roots, rootKeyUsrLib, rel(binPath))
	dirMP := mpFor(p.roots, rootKeyUsrLib, rel(dirPath))

	live, err := p.engine.LiveFileState(binMP, true, false)
	if err != nil {
		return false, fmt.Errorf("realitynode: read previous version binary: %w", err)
	}
	binPre := transaction.PathState{
		Exists: true, Type: transaction.PathTypeFile, Size: live.Size, SHA256: binEntry.SHA256,
		Mode: binEntry.Mode, UID: uint32(binEntry.UID), GID: uint32(binEntry.GID),
	}
	if live != binPre {
		return false, fmt.Errorf("realitynode: previous version %s binary no longer matches the manifest; refusing to remove it", version)
	}
	dirPre := transaction.PathState{
		Exists: true, Type: transaction.PathTypeDir,
		Mode: dirEntry.Mode, UID: uint32(dirEntry.UID), GID: uint32(dirEntry.GID),
	}
	steps := []transaction.Step{
		{ID: "cleanup-old-binary", Kind: transaction.KindRemoveFile, Target: binMP.TargetKey(), Pre: binPre, Post: notExist(), Status: transaction.StatusPending},
		{ID: "cleanup-old-versiondir", Kind: transaction.KindRemoveDir, Target: dirMP.TargetKey(), Pre: dirPre, Post: notExist(), Status: transaction.StatusPending},
	}
	if err := p.appendSteps(steps...); err != nil {
		return false, err
	}
	return true, lifecycleHook("cleanup-registered")
}

// doOverwriteFile implements "snapshot当前内容,再write_file新内容" (spec
// §8.2) for a managed file that already exists.
func (p *planner) doOverwriteFile(ctx context.Context, id, rootKey, relPath string, data []byte, mode os.FileMode, uid, gid uint32, dynamic bool) error {
	mp := mpFor(p.roots, rootKey, relPath)
	live, err := p.engine.LiveFileState(mp, !dynamic, dynamic)
	if err != nil {
		return fmt.Errorf("realitynode: read live state of %s: %w", mp.TargetKey(), err)
	}
	snapTmp := p.seq.next()
	if err := p.appendStep(transaction.Step{ID: id + "-snap", Kind: transaction.KindSnapshot, Target: mp.TargetKey(), Pre: live, Post: live, Status: transaction.StatusPending, Temps: []string{snapTmp}}); err != nil {
		return err
	}
	if err := lifecycleHook("reg:" + id + "-snap"); err != nil {
		return err
	}
	if err := p.engine.Snapshot(ctx, id+"-snap", mp, p.snapDir, snapTmp); err != nil {
		return err
	}
	if err := lifecycleHook("done:" + id + "-snap"); err != nil {
		return err
	}
	return p.doWriteFile(ctx, id+"-write", rootKey, relPath, data, mode, uid, gid, live, dynamic)
}

// doSnapshot registers and executes a snapshot step for an existing managed
// file and returns the live state it recorded (the Pre of the removal that
// follows). dynamic files (secrets.json, instance.json) are identified by
// schema name, everything else by content hash.
func (p *planner) doSnapshot(ctx context.Context, id, rootKey, relPath string, dynamic bool) (transaction.PathState, error) {
	mp := mpFor(p.roots, rootKey, relPath)
	live, err := p.engine.LiveFileState(mp, !dynamic, dynamic)
	if err != nil {
		return live, fmt.Errorf("realitynode: read live state of %s: %w", mp.TargetKey(), err)
	}
	snapTmp := p.seq.next()
	sid := id + "-snap"
	if err := p.appendStep(transaction.Step{ID: sid, Kind: transaction.KindSnapshot, Target: mp.TargetKey(), Pre: live, Post: live, Status: transaction.StatusPending, Temps: []string{snapTmp}}); err != nil {
		return live, err
	}
	if err := lifecycleHook("reg:" + sid); err != nil {
		return live, err
	}
	if err := p.engine.Snapshot(ctx, sid, mp, p.snapDir, snapTmp); err != nil {
		return live, err
	}
	return live, lifecycleHook("done:" + sid)
}

// doRemoveFile registers and executes a remove_file step whose Pre is the
// state its snapshot recorded.
func (p *planner) doRemoveFile(ctx context.Context, id, rootKey, relPath string, pre transaction.PathState) error {
	mp := mpFor(p.roots, rootKey, relPath)
	if err := p.appendStep(transaction.Step{ID: id, Kind: transaction.KindRemoveFile, Target: mp.TargetKey(), Pre: pre, Post: notExist(), Status: transaction.StatusPending}); err != nil {
		return err
	}
	if err := lifecycleHook("reg:" + id); err != nil {
		return err
	}
	if err := p.engine.RemoveFile(ctx, id, mp); err != nil {
		return err
	}
	return lifecycleHook("done:" + id)
}

// doRemoveDir registers and executes a remove_dir step. Its Pre is the
// directory's live mode/owner, which is also exactly what a rollback re-creates.
func (p *planner) doRemoveDir(ctx context.Context, id, rootKey, relPath string) error {
	mp := mpFor(p.roots, rootKey, relPath)
	live, _, err := p.engine.LiveDirState(mp)
	if err != nil {
		return fmt.Errorf("realitynode: read live state of %s: %w", mp.TargetKey(), err)
	}
	if !live.Exists {
		return fmt.Errorf("realitynode: %s does not exist", mp.TargetKey())
	}
	if err := p.appendStep(transaction.Step{ID: id, Kind: transaction.KindRemoveDir, Target: mp.TargetKey(), Pre: live, Post: notExist(), Status: transaction.StatusPending}); err != nil {
		return err
	}
	if err := lifecycleHook("reg:" + id); err != nil {
		return err
	}
	if err := p.engine.RemoveDir(ctx, id, mp); err != nil {
		return err
	}
	return lifecycleHook("done:" + id)
}
