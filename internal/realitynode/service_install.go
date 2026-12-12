package realitynode

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"os"
	"path/filepath"
)

// checkNoInstanceTraces is install's post-lock "目标路径冲突" recheck
// (spec §8 table): none of the instance's asset roots or its transaction
// area/tombstone may exist.
func checkNoInstanceTraces(env *Env) error {
	for _, p := range []string{env.Roots.SystemdUnit, env.Roots.ConfigDir, env.Roots.StateDir, env.Roots.BinDir, env.Roots.TxnDir} {
		if _, err := os.Lstat(p); err == nil {
			return fmt.Errorf("realitynode: %s already exists; refusing to install over it", p)
		}
	}
	if matches, _ := filepath.Glob(env.Roots.TombstoneGlob); len(matches) > 0 {
		return fmt.Errorf("realitynode: leftover transaction tombstone %s exists", matches[0])
	}
	return nil
}

// --- Install (spec §8.1) ---

// InstallPlan is PrecheckInstall's outcome, handed to RunInstall (after the
// caller took its locks) so the post-lock recheck does not redo the
// caller-visible warnings.
type InstallPlan struct {
	Params        InstallParams
	SelfcheckPort int
	Warnings      []string
}

// PrecheckInstall is spec §8's step 3 "快速预检", run *before* any lock is
// taken: parameters, OS/arch/systemd, instance state, disk space,
// listen_port bindability, selfcheck_port selection, ufw warning and the
// §9.1 dest probe. It modifies nothing.
func PrecheckInstall(ctx context.Context, env *Env, params InstallParams) (InstallPlan, error) {
	if err := ValidateInstallParams(params); err != nil {
		return InstallPlan{}, fmt.Errorf("invalid parameters: %w", err)
	}
	if err := checkPlatform(env); err != nil {
		return InstallPlan{}, err
	}
	if state := DetectInstanceState(env.FS, env.Roots); state.Status != StatusNotInstalled {
		return InstallPlan{}, fmt.Errorf("realitynode: instance is not eligible for install (status=%v, reasons=%v)", state.Status, state.Reasons)
	}
	checkDisk := env.CheckDiskSpace
	if checkDisk == nil {
		checkDisk = defaultCheckDiskSpace
	}
	if err := checkDisk(filepath.Dir(env.Roots.StateDir), minInstallDiskBytes); err != nil {
		return InstallPlan{}, err
	}
	checkBind := env.CheckPortBindable
	if checkBind == nil {
		checkBind = defaultCheckPortBindable
	}
	if ok, detail := checkBind(params.Port); !ok {
		return InstallPlan{}, fmt.Errorf("realitynode: listen_port %d not bindable: %s", params.Port, detail)
	}
	selfcheckPort, err := SelectSelfcheckPort(params.Port, env.PortRange, env.PortBind, env.RandIntn)
	if err != nil {
		return InstallPlan{}, err
	}

	plan := InstallPlan{Params: params, SelfcheckPort: selfcheckPort}
	if env.UFWActive != nil {
		if active, _ := env.UFWActive(); active {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("ufw is active on this host; also allow TCP %d in your cloud security group", params.Port))
		}
	}
	destResult, destCat, err := ProbeDest(ctx, params.SNI, env.TLSDialer, env.NewTimeout)
	if err != nil {
		return InstallPlan{}, fmt.Errorf("realitynode: dest probe %s:443 failed (%v): %w", params.SNI, destCat, err)
	}
	if !destResult.NegotiatedH2 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("dest %s:443 did not negotiate ALPN h2 (informational only)", params.SNI))
	}
	return plan, nil
}

// Install runs PrecheckInstall then RunInstall back to back, for callers
// (tests) that do not need to interpose their own locking.
func Install(ctx context.Context, env *Env, params InstallParams) Result {
	plan, err := PrecheckInstall(ctx, env, params)
	if err != nil {
		return preTxnFail(err)
	}
	return RunInstall(ctx, env, plan)
}

// RunInstall is everything after the locks are held: spec §8's step 5
// recheck (instance state, target path conflicts, both ports) followed by
// the transaction (§8.1 steps 1-8). The subscription-center role recheck
// belongs to the caller (internal/role is deliberately not imported here).
func RunInstall(ctx context.Context, env *Env, plan InstallPlan) Result {
	params := plan.Params
	warnings := append([]string(nil), plan.Warnings...)

	if state := DetectInstanceState(env.FS, env.Roots); state.Status != StatusNotInstalled {
		return preTxnFail(fmt.Errorf("realitynode: instance is no longer eligible for install (status=%v, reasons=%v)", state.Status, state.Reasons))
	}
	if err := checkNoInstanceTraces(env); err != nil {
		return preTxnFail(err)
	}
	checkBind := env.CheckPortBindable
	if checkBind == nil {
		checkBind = defaultCheckPortBindable
	}
	if ok, detail := checkBind(params.Port); !ok {
		return preTxnFail(fmt.Errorf("realitynode: listen_port %d not bindable: %s", params.Port, detail))
	}
	canBind := env.PortBind
	if canBind == nil {
		canBind = defaultPortBinder
	}
	selfcheckPort := plan.SelfcheckPort
	if !canBind(selfcheckPort) {
		return preTxnFail(fmt.Errorf("realitynode: selfcheck_port %d is no longer bindable on 127.0.0.1", selfcheckPort))
	}

	localCIDRs, err := LocalAddressCIDRs(ctx, params.Server, env.InterfaceLister, env.Resolver)
	if err != nil {
		return preTxnFail(fmt.Errorf("realitynode: compute local address reject list: %w", err))
	}
	pinnedSHA, pinnedOK := env.pinnedSHA256(env.GOARCH)
	if !pinnedOK {
		return preTxnFail(fmt.Errorf("realitynode: no pinned sing-box hash for architecture %q", env.GOARCH))
	}

	version := env.pinnedVersion()
	layout := newInstanceLayout(env.Roots, version)
	binaryPath := versionBinaryPath(env.Roots, version)
	gate := gateFor(env, params.Port, env.Roots.Config, func() string { return binaryPath })

	t, err := beginTxn(ctx, env, beginOpts{op: "install", versions: []string{version}, versionAfter: version, recoveryGate: gate})
	if err != nil {
		return preTxnFail(err)
	}
	defer t.close()
	t.warnings = warnings
	p := t.p
	uid32, gid32 := t.uid, t.gid

	if err := lifecycleHook("began"); err != nil {
		return t.wrapUp(ctx, err)
	}

	// --- §6/§8.1 step 1: download + verify, inside dl/ ---
	dlDir, err := mkTxnSubdir(t.store.Dir(), "dl", 0700)
	if err != nil {
		return t.wrapUp(ctx, err)
	}
	defer dlDir.Close()
	dlPath := dlDirPath(env.Roots, "")
	dlResult, err := DownloadSingbox(ctx, dlDir, env.Downloader, env.GOARCH, version, pinnedSHA, env.NewTimeout)
	if err != nil {
		return t.wrapUp(ctx, fmt.Errorf("download sing-box: %w", err))
	}
	extracted := filepath.Join(dlPath, dlResult.Name)
	if err := VerifyVersion(ctx, env.Runner, extracted, dlResult.Version); err != nil {
		return t.wrapUp(ctx, err)
	}
	binData, err := os.ReadFile(extracted)
	if err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := lifecycleHook("downloaded"); err != nil {
		return t.wrapUp(ctx, err)
	}

	// --- §8.1 steps 2-3: identity + config ---
	identity, err := GenerateIdentity(env.randReader())
	if err != nil {
		return t.wrapUp(ctx, err)
	}
	configBytes, err := GenerateServerConfig(ServerConfigParams{
		ListenPort: params.Port, SelfcheckPort: selfcheckPort, SNI: params.SNI,
		UUID: identity.UUID, PrivateKey: identity.PrivateKey, ShortID: identity.ShortID,
		LocalCIDRs: localCIDRs,
	})
	if err != nil {
		return t.wrapUp(ctx, err)
	}

	// --- §8.1 step 4: check, against a throwaway copy inside dl/ ---
	if _, err := writePlainFile(dlDir, "check-config.json", configBytes, 0600); err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := VerifyConfig(ctx, env.Runner, extracted, filepath.Join(dlPath, "check-config.json")); err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := lifecycleHook("checked"); err != nil {
		return t.wrapUp(ctx, err)
	}
	unitBytes := RenderUnit(version)

	// --- §8.1 step 5: write every asset ---
	mkdir := func(id, rootKey, rel string, mode os.FileMode) error {
		f, err := p.doMkdir(ctx, id, rootKey, rel, mode, uid32, gid32, false)
		if f != nil {
			f.Close()
		}
		return err
	}
	if err := mkdir("mkdir-etc", rootKeyEtc, layout.configDirRel, 0700); err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := p.doWriteFile(ctx, "write-config", rootKeyEtc, layout.configRel, configBytes, 0600, uid32, gid32, notExist(), false); err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := mkdir("mkdir-statedir", rootKeyVarLib, layout.stateDirRel, 0700); err != nil {
		return t.wrapUp(ctx, err)
	}
	secretsBytes, _ := json.Marshal(SecretsFile{Schema: dynamicFileSchema, UUID: identity.UUID, PrivateKey: identity.PrivateKey, ShortID: identity.ShortID})
	if err := p.doWriteFile(ctx, "write-secrets", rootKeyVarLib, layout.secretsRel, secretsBytes, 0600, uid32, gid32, notExist(), true); err != nil {
		return t.wrapUp(ctx, err)
	}
	instanceBytes, _ := json.Marshal(InstanceFile{Schema: dynamicFileSchema, Name: params.Name, Server: params.Server, ListenPort: params.Port, SNI: params.SNI, SelfcheckPort: selfcheckPort})
	if err := p.doWriteFile(ctx, "write-instance", rootKeyVarLib, layout.instanceRel, instanceBytes, 0600, uid32, gid32, notExist(), true); err != nil {
		return t.wrapUp(ctx, err)
	}
	for _, m := range []struct{ id, rel string }{
		{"mkdir-bindir", layout.binDirRel}, {"mkdir-versions", layout.versionsDirRel}, {"mkdir-version", layout.versionDirRel},
	} {
		if err := mkdir(m.id, rootKeyUsrLib, m.rel, 0755); err != nil {
			return t.wrapUp(ctx, err)
		}
	}
	if err := p.doWriteFile(ctx, "write-binary", rootKeyUsrLib, layout.binaryRel, binData, 0755, uid32, gid32, notExist(), false); err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := p.doWriteFile(ctx, "write-unit", rootKeySystemd, layout.unitRel, unitBytes, 0644, uid32, gid32, notExist(), false); err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := lifecycleHook("install:after-assets-written"); err != nil {
		return t.wrapUp(ctx, err)
	}

	// --- §8.1 steps 6-7: systemd, gate, selfcheck (client = the installed
	// private sing-box, spec §9.3) ---
	if err := t.startAndVerify(ctx, serviceStart{
		listenPort: params.Port, selfcheckPort: selfcheckPort, sni: params.SNI,
		uuid: identity.UUID, privateKey: identity.PrivateKey, shortID: identity.ShortID,
		clientBinary: binaryPath, gate: gate,
	}); err != nil {
		return t.wrapUp(ctx, err)
	}

	// --- §8.1 step 8: manifest + commit ---
	_, manifestBytes, err := buildManifest(env, uid32, gid32, unitBytes, configBytes, versionRecord{version, hashHex(binData)}, nil)
	if err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := p.doWriteFile(ctx, "write-manifest", rootKeyVarLib, layout.manifestRel, manifestBytes, 0600, uid32, gid32, notExist(), false); err != nil {
		return t.wrapUp(ctx, err)
	}
	result := t.commit(ctx)
	if result.HasOutcome && result.Outcome == transaction.OutcomeCommitted && result.Err == nil {
		result.Stdout = InstallOutput(RegisterParams{
			Server: params.Server, ListenPort: params.Port, UUID: identity.UUID,
			PublicKey: mustDerivePublicKey(identity.PrivateKey), ShortID: identity.ShortID,
			SNI: params.SNI, Name: params.Name,
		})
	}
	return result
}
