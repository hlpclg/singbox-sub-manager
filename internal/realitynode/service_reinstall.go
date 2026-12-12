package realitynode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"os"
	"path/filepath"
)

// --- Reinstall (spec §8.2) ---

// ReinstallParams is reinstall's only accepted input (spec §8.2:
// "不接受--name、--server、--port、--sni（传入返回2）" is enforced by the
// CLI layer's strict parsing, before Reinstall is ever called).
// SingboxVersion/SingboxSHA256 must both be empty (refresh to the
// compiled-in pinned version) or both set (spec §6: "缺少任一个都是退出码
// 2" — also a CLI-layer check; PrecheckReinstall re-enforces it).
type ReinstallParams struct {
	SingboxVersion string
	SingboxSHA256  string
}

// ReinstallPlan is PrecheckReinstall's outcome.
type ReinstallPlan struct {
	Params        ReinstallParams
	FromInstalled bool
}

// PrecheckReinstall is spec §8's step 3 for reinstall, before any lock:
// argument pairing, OS/arch/systemd and that the instance is in one of the
// two eligible states. It modifies nothing.
func PrecheckReinstall(ctx context.Context, env *Env, params ReinstallParams) (ReinstallPlan, error) {
	if (params.SingboxVersion == "") != (params.SingboxSHA256 == "") {
		return ReinstallPlan{}, errors.New("realitynode: --singbox-version and --singbox-sha256 must both be given, or both omitted")
	}
	if err := checkPlatform(env); err != nil {
		return ReinstallPlan{}, err
	}
	state := DetectInstanceState(env.FS, env.Roots)
	switch state.Status {
	case StatusInstalled:
		return ReinstallPlan{Params: params, FromInstalled: true}, nil
	case StatusUninstalledKeepIdentity:
		return ReinstallPlan{Params: params, FromInstalled: false}, nil
	default:
		return ReinstallPlan{}, fmt.Errorf("realitynode: instance not eligible for reinstall (status=%v, reasons=%v)", state.Status, state.Reasons)
	}
}

// Reinstall runs PrecheckReinstall then RunReinstall back to back.
func Reinstall(ctx context.Context, env *Env, params ReinstallParams) Result {
	plan, err := PrecheckReinstall(ctx, env, params)
	if err != nil {
		return preTxnFail(err)
	}
	return RunReinstall(ctx, env, plan)
}

func readManifestFile(env *Env) (Manifest, error) {
	data, err := env.FS.ReadFile(env.Roots.Manifest)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// RunReinstall is everything after the locks are held: the §8 recheck
// (instance state — the source may have changed since PrecheckReinstall —
// and, for the "uninstalled" source, listen_port bindability), then the
// §8.2 transaction. selfcheck_port is re-verified inside and reselected if
// it can no longer be bound.
func RunReinstall(ctx context.Context, env *Env, plan ReinstallPlan) Result {
	params := plan.Params
	if (params.SingboxVersion == "") != (params.SingboxSHA256 == "") {
		return preTxnFail(errors.New("realitynode: --singbox-version and --singbox-sha256 must both be given, or both omitted"))
	}
	var fromInstalled bool
	switch state := DetectInstanceState(env.FS, env.Roots); state.Status {
	case StatusInstalled:
		fromInstalled = true
	case StatusUninstalledKeepIdentity:
		fromInstalled = false
	default:
		return preTxnFail(fmt.Errorf("realitynode: instance is no longer eligible for reinstall (status=%v, reasons=%v)", state.Status, state.Reasons))
	}

	secrets, inst, err := readSecretsAndInstance(env)
	if err != nil {
		return preTxnFail(fmt.Errorf("realitynode: read existing identity: %w", err))
	}
	oldManifest, err := readManifestFile(env)
	if err != nil {
		return preTxnFail(fmt.Errorf("realitynode: read existing manifest: %w", err))
	}

	// Which versions exist on disk *and* are registered (spec §5.2/§6).
	oldCur, oldPrev := "", ""
	if fromInstalled {
		oldCur, oldPrev = oldManifest.SingboxCurrent, oldManifest.SingboxPrevious
	}

	explicit := params.SingboxVersion != ""
	target := params.SingboxVersion
	if target == "" {
		target = env.pinnedVersion()
	}
	targetExists := fromInstalled && (target == oldCur || (oldPrev != "" && target == oldPrev))

	// The retained previous version of the manifest this run writes. Both
	// the manifest and the post-commit cleanup decision derive from this one
	// value, so they can never disagree about which versions are kept.
	newPrev := ""
	switch {
	case !fromInstalled:
		newPrev = ""
	case target == oldCur:
		newPrev = oldPrev
	default: // new version, or switching back to the previous one
		newPrev = oldCur
	}

	var existingHash string
	if targetExists {
		h, ok := registeredBinHash(env, oldManifest, target)
		if !ok {
			return preTxnFail(fmt.Errorf("realitynode: manifest does not register a binary hash for existing version %s", target))
		}
		existingHash = h
	} else if _, err := os.Lstat(filepath.Join(env.Roots.BinDir, "versions", target)); err == nil {
		// An on-disk version directory the manifest does not register
		// would make the mkdir step fail halfway through the transaction;
		// refuse up front instead (spec §7.1: unregistered paths are
		// never adopted).
		return preTxnFail(fmt.Errorf("realitynode: %s exists but is not registered in the manifest; refusing to reinstall over it", filepath.Join(env.Roots.BinDir, "versions", target)))
	}

	if !fromInstalled {
		checkBind := env.CheckPortBindable
		if checkBind == nil {
			checkBind = defaultCheckPortBindable
		}
		if ok, detail := checkBind(inst.ListenPort); !ok {
			return preTxnFail(fmt.Errorf("realitynode: listen_port %d not bindable: %s", inst.ListenPort, detail))
		}
	}
	selfcheckPort := inst.SelfcheckPort
	selfcheckPortChanged := false
	canBind := env.PortBind
	if canBind == nil {
		canBind = defaultPortBinder
	}
	if !canBind(selfcheckPort) {
		newPort, err := SelectSelfcheckPort(inst.ListenPort, env.PortRange, env.PortBind, env.RandIntn)
		if err != nil {
			return preTxnFail(err)
		}
		selfcheckPort = newPort
		selfcheckPortChanged = true
	}

	localCIDRs, err := LocalAddressCIDRs(ctx, inst.Server, env.InterfaceLister, env.Resolver)
	if err != nil {
		return preTxnFail(fmt.Errorf("realitynode: compute local address reject list: %w", err))
	}
	configBytes, err := GenerateServerConfig(ServerConfigParams{
		ListenPort: inst.ListenPort, SelfcheckPort: selfcheckPort, SNI: inst.SNI,
		UUID: secrets.UUID, PrivateKey: secrets.PrivateKey, ShortID: secrets.ShortID,
		LocalCIDRs: localCIDRs,
	})
	if err != nil {
		return preTxnFail(err)
	}

	layout := newInstanceLayout(env.Roots, target)
	targetBin := versionBinaryPath(env.Roots, target)
	forwardGate := gateFor(env, inst.ListenPort, env.Roots.Config, func() string { return targetBin })
	// Rollback re-runs the §9.2 gate against the *pre-transaction*
	// manifest's binary (spec §7.4 step 5).
	rollbackBin := targetBin
	if fromInstalled {
		rollbackBin = versionBinaryPath(env.Roots, oldCur)
	}
	rollbackGate := gateFor(env, inst.ListenPort, env.Roots.Config, func() string { return rollbackBin })

	versions := []string{target}
	for _, v := range []string{oldCur, oldPrev} {
		if v != "" && v != target {
			versions = append(versions, v)
		}
	}
	t, err := beginTxn(ctx, env, beginOpts{
		op: "reinstall", versions: versions,
		versionBefore: oldCur, versionAfter: target, recoveryGate: rollbackGate,
	})
	if err != nil {
		return preTxnFail(err)
	}
	defer t.close()
	p := t.p
	uid32, gid32 := t.uid, t.gid

	if err := lifecycleHook("began"); err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := t.openSnapDir(); err != nil {
		return t.wrapUp(ctx, err)
	}

	// --- binary: reuse an existing registered version, or download ---
	dlDir, err := mkTxnSubdir(t.store.Dir(), "dl", 0700)
	if err != nil {
		return t.wrapUp(ctx, err)
	}
	defer dlDir.Close()
	dlPath := dlDirPath(env.Roots, "")

	var binData []byte // bytes to write when the target version is new
	checkBin := targetBin
	binHash := existingHash
	needDownload := !targetExists || explicit
	if needDownload {
		dlVersion, dlSHA := params.SingboxVersion, params.SingboxSHA256
		if !explicit {
			var ok bool
			dlSHA, ok = env.pinnedSHA256(env.GOARCH)
			if !ok {
				return t.wrapUp(ctx, fmt.Errorf("realitynode: no pinned sing-box hash for architecture %q", env.GOARCH))
			}
			dlVersion = env.pinnedVersion()
		}
		dlResult, err := DownloadSingbox(ctx, dlDir, env.Downloader, env.GOARCH, dlVersion, dlSHA, env.NewTimeout)
		if err != nil {
			return t.wrapUp(ctx, fmt.Errorf("download sing-box: %w", err))
		}
		extracted := filepath.Join(dlPath, dlResult.Name)
		if err := VerifyVersion(ctx, env.Runner, extracted, dlResult.Version); err != nil {
			return t.wrapUp(ctx, err)
		}
		data, err := os.ReadFile(extracted)
		if err != nil {
			return t.wrapUp(ctx, err)
		}
		if targetExists {
			// The version is already installed and registered: the
			// download only proves the caller's explicit hash; the bytes
			// must equal what is installed, otherwise the two cannot both
			// be right and nothing is modified (spec §6).
			if hashHex(data) != existingHash {
				return t.wrapUp(ctx, fmt.Errorf("realitynode: downloaded sing-box %s differs from the installed, registered %s; refusing to reinstall", target, target))
			}
		} else {
			binData = data
			binHash = hashHex(data)
			checkBin = extracted
		}
	}
	if err := lifecycleHook("downloaded"); err != nil {
		return t.wrapUp(ctx, err)
	}

	// --- §6 step 4 / §8.1 step 4: sing-box check of the *new* config with
	// the binary that will run it (the reused installed one, or the freshly
	// downloaded one), strictly before any managed path is modified ---
	if _, err := writePlainFile(dlDir, "check-config.json", configBytes, 0600); err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := VerifyConfig(ctx, env.Runner, checkBin, filepath.Join(dlPath, "check-config.json")); err != nil {
		return t.wrapUp(ctx, err)
	}
	if err := lifecycleHook("checked"); err != nil {
		return t.wrapUp(ctx, err)
	}
	unitBytes := RenderUnit(target)

	// --- config + unit: snapshot-then-write when present, plain write
	// when absent ("如存在") ---
	if fromInstalled {
		if err := p.doOverwriteFile(ctx, "config", rootKeyEtc, layout.configRel, configBytes, 0600, uid32, gid32, false); err != nil {
			return t.wrapUp(ctx, err)
		}
		if err := p.doOverwriteFile(ctx, "unit", rootKeySystemd, layout.unitRel, unitBytes, 0644, uid32, gid32, false); err != nil {
			return t.wrapUp(ctx, err)
		}
	} else {
		f, err := p.doMkdir(ctx, "mkdir-etc", rootKeyEtc, layout.configDirRel, 0700, uid32, gid32, false)
		if f != nil {
			f.Close()
		}
		if err != nil {
			return t.wrapUp(ctx, err)
		}
		if err := p.doWriteFile(ctx, "write-config", rootKeyEtc, layout.configRel, configBytes, 0600, uid32, gid32, notExist(), false); err != nil {
			return t.wrapUp(ctx, err)
		}
		if err := p.doWriteFile(ctx, "write-unit", rootKeySystemd, layout.unitRel, unitBytes, 0644, uid32, gid32, notExist(), false); err != nil {
			return t.wrapUp(ctx, err)
		}
	}

	// --- instance.json: snapshot-then-write, only when selfcheck_port changed ---
	if selfcheckPortChanged {
		instanceBytes, _ := json.Marshal(InstanceFile{Schema: dynamicFileSchema, Name: inst.Name, Server: inst.Server, ListenPort: inst.ListenPort, SNI: inst.SNI, SelfcheckPort: selfcheckPort})
		if err := p.doOverwriteFile(ctx, "instance", rootKeyVarLib, layout.instanceRel, instanceBytes, 0600, uid32, gid32, true); err != nil {
			return t.wrapUp(ctx, err)
		}
	}

	// --- private binary: rebuild the directory chain when coming from the
	// uninstalled source (its bin dir was removed), then the new version's
	// directory and binary. An already-registered version needs no writes.
	if !targetExists {
		mkdir := func(id, rel string) error {
			f, err := p.doMkdir(ctx, id, rootKeyUsrLib, rel, 0755, uid32, gid32, false)
			if f != nil {
				f.Close()
			}
			return err
		}
		if !fromInstalled {
			if err := mkdir("mkdir-bindir", layout.binDirRel); err != nil {
				return t.wrapUp(ctx, err)
			}
			if err := mkdir("mkdir-versions", layout.versionsDirRel); err != nil {
				return t.wrapUp(ctx, err)
			}
		}
		if err := mkdir("mkdir-version", layout.versionDirRel); err != nil {
			return t.wrapUp(ctx, err)
		}
		if err := p.doWriteFile(ctx, "write-binary", rootKeyUsrLib, layout.binaryRel, binData, 0755, uid32, gid32, notExist(), false); err != nil {
			return t.wrapUp(ctx, err)
		}
	}
	if err := lifecycleHook("reinstall:after-assets-written"); err != nil {
		return t.wrapUp(ctx, err)
	}

	if err := t.startAndVerify(ctx, serviceStart{
		restart:    true,
		listenPort: inst.ListenPort, selfcheckPort: selfcheckPort, sni: inst.SNI,
		uuid: secrets.UUID, privateKey: secrets.PrivateKey, shortID: secrets.ShortID,
		clientBinary: targetBin, gate: forwardGate,
	}); err != nil {
		return t.wrapUp(ctx, err)
	}

	// --- manifest: current + retained previous version, both registered ---
	var prevRec *versionRecord
	if newPrev != "" {
		h, ok := registeredBinHash(env, oldManifest, newPrev)
		if !ok {
			return t.wrapUp(ctx, fmt.Errorf("realitynode: manifest does not register a binary hash for retained version %s", newPrev))
		}
		prevRec = &versionRecord{version: newPrev, binHash: h}
	}
	_, manifestBytes, err := buildManifest(env, uid32, gid32, unitBytes, configBytes, versionRecord{version: target, binHash: binHash}, prevRec)
	if err != nil {
		return t.wrapUp(ctx, err)
	}
	// manifest.json exists in both source states, so this is an overwrite.
	if err := p.doOverwriteFile(ctx, "manifest", rootKeyVarLib, layout.manifestRel, manifestBytes, 0600, uid32, gid32, false); err != nil {
		return t.wrapUp(ctx, err)
	}

	// --- forward cleanup (spec §6/§7.5): a registered version that falls
	// out of the two-version window is removed after commit ---
	// A registered version is removed only when the new manifest no longer
	// keeps it (neither as current nor as previous).
	if fromInstalled && oldPrev != "" && oldPrev != newPrev && oldPrev != target {
		registered, err := p.registerVersionCleanup(oldManifest, oldPrev)
		if err != nil {
			return t.wrapUp(ctx, err)
		}
		if !registered {
			t.warnings = append(t.warnings, fmt.Sprintf("previous sing-box version %s is not registered in the manifest; it was left in place", oldPrev))
		}
	}

	result := t.commit(ctx)
	if result.HasOutcome && result.Outcome == transaction.OutcomeCommitted && result.Err == nil {
		rp := RegisterParams{
			Server: inst.Server, ListenPort: inst.ListenPort, UUID: secrets.UUID,
			PublicKey: mustDerivePublicKey(secrets.PrivateKey), ShortID: secrets.ShortID,
			SNI: inst.SNI, Name: inst.Name,
		}
		if fromInstalled {
			result.Stdout = ReinstallFromInstalledOutput(rp)
		} else {
			result.Stdout = ReinstallFromUninstalledOutput(rp)
		}
	}
	return result
}
