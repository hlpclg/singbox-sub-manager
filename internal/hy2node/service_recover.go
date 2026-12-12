package hy2node

import (
	"context"
	"errors"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"os"
	"path/filepath"
	"strings"
)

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
