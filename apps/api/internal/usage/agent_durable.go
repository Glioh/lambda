package usage

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Glioh/lambda/apps/api/internal/usage/internal/usagedb"
)

// Bounds of a confirmed hold's dispatch window (ADR 0017 amendment 2026-12-12). A quote admits
// paid operations for five minutes; a durable run that waits for an owner decision may extend
// that window, never its ceiling or prices.
const (
	AgentQuoteWindow           = 5 * time.Minute
	AgentMaxDispatchWindow     = 30 * time.Minute
	AgentMaxDispatchExtensions = 4
	agentReconcileAfter        = 72 * time.Hour
)

// ExtendAgentDispatch moves a pending bill's last-dispatch deadline to dispatchBy. It is keyed by
// extensionID, the owner decision that resumed the run: repeating it returns the recorded
// deadline. dispatchBy must lie within one quote window from now and within
// AgentMaxDispatchWindow of the hold; a run gets at most AgentMaxDispatchExtensions. The ceiling,
// rate card and every exposure limit are unchanged, so an extension adds no liability; it only
// lets already reserved budget be used after the wait. Settled bills cannot be extended.
//
//nolint:gocognit // Replay, bounds, count and the reconcile move stay in one transaction.
func (s *Service) ExtendAgentDispatch(
	ctx context.Context, userID, runID, extensionID uuid.UUID, dispatchBy time.Time,
) (time.Time, error) {
	if userID == uuid.Nil || runID == uuid.Nil || extensionID == uuid.Nil {
		return time.Time{}, ErrAgentBudget
	}

	var granted time.Time

	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.queries.WithTx(tx)
		if _, err := q.LockAgentBalance(ctx, userID); err != nil {
			return err
		}

		bill, err := q.GetAgentBill(ctx, usagedb.GetAgentBillParams{RunID: runID, UserID: userID})
		if err != nil {
			return err
		}

		previous, err := q.GetAgentBillExtension(ctx, usagedb.GetAgentBillExtensionParams{
			RunID: runID, ExtensionID: extensionID,
		})
		if err == nil {
			granted = previous.DispatchBy

			return nil
		}

		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		now := time.Now()
		if bill.Charge.Valid || !dispatchBy.After(now) || dispatchBy.After(now.Add(AgentQuoteWindow)) ||
			dispatchBy.After(bill.CreatedAt.Add(AgentMaxDispatchWindow)) {
			return ErrAgentBudget
		}

		count, err := q.CountAgentBillExtensions(ctx, runID)
		if err != nil {
			return err
		}

		if count >= AgentMaxDispatchExtensions {
			return ErrAgentBudget
		}

		stored, err := q.CreateAgentBillExtension(ctx, usagedb.CreateAgentBillExtensionParams{
			RunID: runID, ExtensionID: extensionID, DispatchBy: dispatchBy,
		})
		if err != nil {
			return err
		}

		if n, err := q.ExtendAgentBillReconcile(ctx, usagedb.ExtendAgentBillReconcileParams{
			RunID: runID, UserID: userID, ReconcileBy: stored.Add(agentReconcileAfter),
		}); err != nil || n != 1 {
			return errors.Join(err, ErrAgentBudget)
		}

		granted = stored

		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrAgentBudget
	}

	return granted, err
}

// AgentBill returns a run's receipt; found is false when the run was never billed.
func (s *Service) AgentBill(ctx context.Context, userID, runID uuid.UUID) (AgentBill, bool, error) {
	bill, err := s.queries.GetAgentBill(ctx, usagedb.GetAgentBillParams{RunID: runID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentBill{}, false, nil
	}

	if err != nil {
		return AgentBill{}, false, err
	}

	return billProjection(bill), true, nil
}
