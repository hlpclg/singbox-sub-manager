package hy2node

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"path/filepath"
	"time"
)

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
