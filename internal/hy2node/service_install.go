package hy2node

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"path/filepath"
	"strings"
	"time"
)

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
