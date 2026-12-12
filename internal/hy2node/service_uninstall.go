package hy2node

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"os"
	"path/filepath"
)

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
