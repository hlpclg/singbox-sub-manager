package realitynode

import (
	"context"
	"errors"
	"fmt"
	"github.com/hlpclg/singbox-sub-manager/internal/transaction"
	"os"
	"path/filepath"
	"sort"
)

// --- Recover (spec §8.6, §7.4-§7.6) ---

// RecoverParams is recover's input: Abandon is --abandon (spec §7.4's manual
// escape hatch).
type RecoverParams struct {
	Abandon bool
}

// PrecheckRecover is recover's quick precheck and post-lock recheck alike
// (spec §8: "recover: 实例状态必须是未完成事务").
func PrecheckRecover(env *Env) error {
	if state := DetectInstanceState(env.FS, env.Roots); state.Status != StatusUnfinishedTxn {
		return fmt.Errorf("realitynode: there is no unfinished transaction to recover (status=%v, reasons=%v)", state.Status, state.Reasons)
	}
	return nil
}

func needsAttention(path string, err error) Result { return Result{Err: err, TxnDir: path} }

func recovered(o transaction.Outcome, notices ...string) Result {
	return Result{Recovered: true, RecoveredOutcome: o, Notices: notices}
}

// RunRecover recovers a leftover transaction (spec §8.6) with the caller
// holding L1+L3. Everything is delegated to the one shared engine: a leftover
// tombstone is deleted wholesale without being read (§7.6); an area with no
// journal.json is discarded only when it holds nothing but journal.json.tmp
// (§7.6); otherwise OpenRecoverer's Recoverer resumes the journal exactly as
// the forward paths' own failure handling would — RecoverDetached for
// running/rolling_back/committed, Abandon for --abandon. Success is always
// exit 0; a refused --abandon is exit 1 with nothing changed; anything the
// engine cannot confirm (tampering, unknown schema, a failed gate, a timeout)
// is exit 5 naming the area, which is preserved.
func RunRecover(ctx context.Context, env *Env, params RecoverParams) Result {
	if err := PrecheckRecover(env); err != nil {
		return preTxnFail(err)
	}
	if err := ctx.Err(); err != nil {
		return preTxnFail(fmt.Errorf("realitynode: recover cancelled before it started: %w", err))
	}
	roots, err := openAllRoots(env.Roots, env.TrustedOwnerUID)
	if err != nil {
		return preTxnFail(err)
	}
	defer roots.closeAll()

	var notices []string
	tombs, _ := env.FS.Glob(env.Roots.TombstoneGlob)
	sort.Strings(tombs)
	for _, tomb := range tombs {
		if filepath.Dir(tomb) != filepath.Dir(env.Roots.StateDir) {
			return needsAttention(tomb, fmt.Errorf("realitynode: unexpected tombstone location %s", tomb))
		}
		if err := transaction.DeleteTombstone(roots.varLib, filepath.Base(tomb)); err != nil {
			return needsAttention(tomb, fmt.Errorf("realitynode: delete tombstone %s: %w", tomb, err))
		}
		notices = append(notices, "deleted the leftover tombstone "+tomb+" (a finished transaction's remains; its contents were not read)")
	}

	if _, err := os.Lstat(env.Roots.TxnDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return recovered(transaction.OutcomeCommitted, notices...) // only a tombstone was left
		}
		return needsAttention(env.Roots.TxnDir, err)
	}
	switch err := transaction.RecoverEmptyTransactionArea(roots.varLib, txnDirName(env.Roots)); {
	case err == nil:
		return recovered(transaction.OutcomeNoChange, append(notices, "removed a transaction area with no journal: the crash happened while the transaction was starting, so nothing was modified")...)
	case errors.Is(err, transaction.ErrJournalPresent):
		// a journal exists: resume it below
	default:
		return needsAttention(env.Roots.TxnDir, err)
	}
	_ = lifecycleHook("recover:opening")

	rec, closeFn, err := OpenRecoverer(env)
	if err != nil {
		return needsAttention(env.Roots.TxnDir, fmt.Errorf("realitynode: cannot open the leftover transaction: %w", err))
	}
	defer closeFn()

	if params.Abandon {
		// Like every recovery, abandon must not be cut short by a signal
		// halfway through deleting the area.
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), transaction.DefaultRollbackBudget)
		defer cancel()
		outcome, err := rec.Abandon(actx)
		switch {
		case err == nil:
			r := recovered(outcome, notices...)
			r.Warnings = []string{"the transaction was abandoned without restarting the service or running the self-check: the service may not be running; check it with 'systemctl status proxyctl-reality' and 'sudo proxyctl node service show', and run 'reinstall' if needed"}
			return r
		case errors.Is(err, transaction.ErrAbandonNotEligible):
			return preTxnFail(err)
		default:
			return needsAttention(env.Roots.TxnDir, err)
		}
	}

	outcome, err := rec.RecoverDetached(ctx)
	if err != nil {
		return needsAttention(env.Roots.TxnDir, fmt.Errorf("realitynode: recover did not finish: %w", err))
	}
	switch outcome {
	case transaction.OutcomeRolledBack:
		notices = append(notices, "rolled the interrupted operation back to its pre-transaction state")
	case transaction.OutcomeCommitted:
		notices = append(notices, "the interrupted operation had already committed; finished its forward cleanup")
	case transaction.OutcomeNoChange:
		notices = append(notices, "the interrupted operation had modified nothing; its transaction area was removed")
	}
	notices = append(notices, "run 'sudo proxyctl node service show' to see the current state")
	return recovered(outcome, notices...)
}
