package usage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Glioh/lambda/apps/api/internal/usage/internal/usagedb"
)

// RunAgentReconciliation is process-owned maintenance, cancelled and joined at shutdown.
func (s *Service) RunAgentReconciliation(ctx context.Context, logger *slog.Logger) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for {
		health, healthErr := s.queries.AgentBillingHealth(ctx)
		if healthErr == nil && health.Alert > 0 {
			logger.WarnContext(ctx, "agent billing pending alert", "pending", health.Pending, "overdue", health.Overdue)
		}

		if err := s.ReconcileExpiredAgent(ctx); err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "agent billing reconciliation failed", "error_class", "database")
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ErrAgentBudget rejects unfunded, exhausted or unconfirmed billing operations.
var ErrAgentBudget = errors.New("agent billing budget unavailable")

// ErrAgentBillingIdentity rejects a stable financial identity reused with changed facts.
var ErrAgentBillingIdentity = errors.New("agent billing identity mismatch")

// AgentQuote is trusted admission input, never a client-supplied price. Amounts are
// micro-USD including tax. The caller must verify its rate card and User confirmation.
type AgentQuote struct {
	Rates           AgentRateCard
	RunID           uuid.UUID
	UserID          uuid.UUID
	Fingerprint     [32]byte
	RateVersion     string
	Ceiling         int64
	SupplierCeiling int64
	ExpiresAt       time.Time
	LastDispatchBy  time.Time
}

// AgentBill is a content-free receipt. A nil Charge is pending, never a zero charge.
type AgentBill struct {
	RateVersion string
	Rates       AgentRateCard
	RunID       uuid.UUID
	Ceiling     int64
	Charge      *int64
	Certainty   string
	Waived      bool
	ReconcileBy time.Time
}

func billProjection(b usagedb.AgentBill) AgentBill {
	var rates AgentRateCard

	_ = json.Unmarshal(b.RateCard, &rates)
	out := AgentBill{
		RunID:       b.RunID,
		Ceiling:     b.Ceiling,
		Certainty:   b.Certainty,
		Waived:      b.Waived,
		ReconcileBy: b.ReconcileBy,
	}
	if b.Charge.Valid {
		out.Charge = &b.Charge.Int64
	}

	out.RateVersion = b.RateVersion
	out.Rates = rates

	return out
}

// AgentPrice applies the approved markup once to a reference subtotal in micro-USD.
// Fractional reference costs must be combined before this boundary; tax is separate.
func AgentPrice(reference int64) (int64, error) {
	return AgentFractionalPrice(reference, 1)
}

// AgentFractionalPrice combines reference costs before rounding once, allowing
// sub-microdollar token prices without floating point or per-call rounding.
func AgentFractionalPrice(numerator, denominator int64) (int64, error) {
	if numerator < 0 || numerator > 2_000_000_000_000_000 || denominator < 1 || denominator > 1_000_000 {
		return 0, ErrAgentBudget
	}

	price := (numerator*5 + denominator*4 - 1) / (denominator * 4)

	return price, nil
}

// AgentOperation binds one maximum liability to a stable logical attempt before I/O.
type AgentOperation struct {
	ID          uuid.UUID
	Digest      [32]byte
	CustomerMax int64
	SupplierMax int64
}

// AdmitAgentOperation returns replay=true for an existing identity: the caller must
// reconcile/replay its result, never reissue a possibly paid operation. Maxima remain
// consumed for the whole run, including cancellation, retries and cleanup uncertainty.
//
//nolint:gocognit // Keep financial checks in the transaction's lock/admission order.
func (s *Service) AdmitAgentOperation(
	ctx context.Context,
	userID, runID uuid.UUID,
	operation AgentOperation,
) (bool, error) {
	if operation.ID == uuid.Nil || operation.Digest == ([32]byte{}) || operation.CustomerMax < 0 ||
		operation.CustomerMax > 1_000_000 ||
		operation.SupplierMax < 0 ||
		operation.SupplierMax > 1_000_000 {
		return false, ErrAgentBudget
	}

	replay := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.queries.WithTx(tx)
		if _, err := q.LockAgentBalance(ctx, userID); err != nil {
			return err
		}

		bill, err := q.GetAgentBill(ctx, usagedb.GetAgentBillParams{RunID: runID, UserID: userID})
		if err != nil {
			return err
		}

		previous, err := q.GetAgentCostOperation(
			ctx,
			usagedb.GetAgentCostOperationParams{RunID: runID, OperationID: operation.ID},
		)
		if err == nil {
			if !bytes.Equal(previous.Digest, operation.Digest[:]) || previous.CustomerMax != operation.CustomerMax ||
				previous.SupplierMax != operation.SupplierMax {
				return ErrAgentBillingIdentity
			}

			replay = true

			return nil
		}

		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		if bill.Charge.Valid || !time.Now().Before(bill.ReconcileBy.Add(-72*time.Hour)) {
			return ErrAgentBudget
		}

		exposure, err := q.AgentOperationExposure(ctx, runID)
		if err != nil {
			return err
		}

		if exposure.Customer+operation.CustomerMax > bill.Ceiling ||
			exposure.Supplier+operation.SupplierMax > bill.SupplierCeiling {
			return ErrAgentBudget
		}

		return q.CreateAgentCostOperation(
			ctx,
			usagedb.CreateAgentCostOperationParams{
				RunID:       runID,
				OperationID: operation.ID,
				Digest:      operation.Digest[:],
				CustomerMax: operation.CustomerMax,
				SupplierMax: operation.SupplierMax,
			},
		)
	})

	return replay, err
}

// FundAgent credits an already verified payment once. No public handler accepts
// arbitrary funding; the payment integration must authenticate and verify the receipt.
func (s *Service) FundAgent(ctx context.Context, userID uuid.UUID, paymentID string, amount int64) error {
	if userID == uuid.Nil || len(paymentID) < 1 || len(paymentID) > 128 || amount < 5_000_000 || amount > 20_000_000 {
		return ErrAgentBudget
	}

	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.queries.WithTx(tx)
		if err := q.EnsureAgentBalance(ctx, userID); err != nil {
			return err
		}

		balance, err := q.LockAgentBalance(ctx, userID)
		if err != nil {
			return err
		}

		previous, err := q.GetAgentFunding(ctx, paymentID)
		if err == nil {
			if previous.UserID != userID || previous.Amount != amount {
				return ErrAgentBillingIdentity
			}

			return nil
		}

		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		if balance+amount > 20_000_000 {
			return ErrAgentBudget
		}

		if err := q.CreateAgentFunding(
			ctx,
			usagedb.CreateAgentFundingParams{PaymentID: paymentID, UserID: userID, Amount: amount},
		); err != nil {
			return err
		}

		return q.SetAgentBalance(ctx, usagedb.SetAgentBalanceParams{UserID: userID, BalanceMicroUsd: balance + amount})
	})
}

// ReserveAgent commits a bounded hold before any paid work. Transactions lock User
// balance then operator admission; they never acquire Chat or run locks or perform I/O.
//
//nolint:gocognit // All replay, balance and supplier checks precede the hold in one transaction.
func (s *Service) ReserveAgent(ctx context.Context, quote AgentQuote) (AgentBill, error) {
	if !quote.Rates.valid() {
		return AgentBill{}, ErrAgentBudget
	}

	rateCard, _ := json.Marshal(quote.Rates)
	if quote.UserID == uuid.Nil || quote.RunID == uuid.Nil || quote.Fingerprint == ([32]byte{}) ||
		len(quote.RateVersion) < 1 || len(quote.RateVersion) > 128 || quote.Ceiling < 1 || quote.Ceiling > 1_000_000 ||
		quote.SupplierCeiling < 0 || quote.SupplierCeiling > 1_000_000 {
		return AgentBill{}, ErrAgentBudget
	}

	var bill usagedb.AgentBill

	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.queries.WithTx(tx)
		if err := q.EnsureAgentBalance(ctx, quote.UserID); err != nil {
			return err
		}

		balance, err := q.LockAgentBalance(ctx, quote.UserID)
		if err != nil {
			return err
		}

		bill, err = q.GetAgentBill(ctx, usagedb.GetAgentBillParams{UserID: quote.UserID, RunID: quote.RunID})
		if err == nil {
			if !bytes.Equal(bill.Fingerprint, quote.Fingerprint[:]) || bill.RateVersion != quote.RateVersion ||
				bill.Ceiling != quote.Ceiling || bill.SupplierCeiling != quote.SupplierCeiling || !sameRateCard(bill.RateCard, quote.Rates) {
				return ErrAgentBillingIdentity
			}

			return nil
		}

		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		now := time.Now()
		if !quote.ExpiresAt.After(now) || quote.ExpiresAt.After(now.Add(5*time.Minute)) ||
			quote.LastDispatchBy.Before(now) || quote.LastDispatchBy.After(now.Add(5*time.Minute)) {
			return ErrAgentBudget
		}

		exposure, err := q.AgentUserExposure(ctx, quote.UserID)
		if err != nil {
			return err
		}

		if exposure.Active != 0 || balance-exposure.Held < quote.Ceiling || exposure.Daily+quote.Ceiling > 5_000_000 ||
			exposure.Monthly+quote.Ceiling > 20_000_000 {
			return ErrAgentBudget
		}

		if _, err = q.LockAgentBillingControl(ctx); err != nil {
			return err
		}

		supplier, err := q.AgentSupplierExposure(ctx)
		if err != nil {
			return err
		}

		if supplier.Daily+quote.SupplierCeiling > 10_000_000 || supplier.Monthly+quote.SupplierCeiling > 100_000_000 {
			return ErrAgentBudget
		}

		bill, err = q.CreateAgentBill(ctx, usagedb.CreateAgentBillParams{
			RunID: quote.RunID, UserID: quote.UserID,
			Fingerprint: quote.Fingerprint[:], RateVersion: quote.RateVersion, Ceiling: quote.Ceiling,
			SupplierCeiling: quote.SupplierCeiling, ReconcileBy: quote.LastDispatchBy.Add(72 * time.Hour),
			RateCard: rateCard,
		})

		return err
	})

	return billProjection(bill), err
}

// AgentSettlement contains trusted, deduplicated, terminal usage evidence. Total is
// the tax-inclusive amount computed under the frozen rate card, never a browser value.
type AgentSettlement struct {
	Usage          *AgentMeteredUsage
	Total          int64
	Certainty      string
	PlatformFault  bool
	EvidenceDigest [32]byte
}

// SettleAgent converts one hold into at most one charge. Partial/unknown reports
// remain pending until the deadline, then are waived; absent facts are never guessed.
//
//nolint:gocognit // Keep idempotency and the sole debit in the same transaction.
func (s *Service) SettleAgent(ctx context.Context, userID, runID uuid.UUID, facts AgentSettlement) (AgentBill, error) {
	if userID == uuid.Nil || runID == uuid.Nil || facts.Total < 0 || facts.EvidenceDigest == ([32]byte{}) ||
		(facts.Certainty != "final" && facts.Certainty != "partial" && facts.Certainty != "unknown") {
		return AgentBill{}, ErrAgentBudget
	}

	data, _ := json.Marshal(facts)
	digest := sha256.Sum256(data)

	var bill usagedb.AgentBill

	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.queries.WithTx(tx)

		balance, err := q.LockAgentBalance(ctx, userID)
		if err != nil {
			return err
		}

		bill, err = q.GetAgentBill(ctx, usagedb.GetAgentBillParams{UserID: userID, RunID: runID})
		if err != nil {
			return err
		}

		if bill.Charge.Valid {
			if !bytes.Equal(bill.SettlementDigest, digest[:]) {
				return ErrAgentBillingIdentity
			}

			return nil
		}

		waived := facts.PlatformFault
		if facts.Certainty == "final" && facts.Total > 0 && !waived {
			var rates AgentRateCard
			if json.Unmarshal(bill.RateCard, &rates) != nil || facts.Usage == nil {
				return ErrAgentBudget
			}

			price, priceErr := MeteredAgentPrice(rates, *facts.Usage)
			if priceErr != nil || price != facts.Total {
				return ErrAgentBillingIdentity
			}
		}

		if facts.Certainty != "final" && !waived {
			if time.Now().Before(bill.ReconcileBy) {
				return nil
			}

			waived = true
		}

		charge := min(facts.Total, bill.Ceiling)
		if waived {
			charge = 0
		}

		if balance < charge {
			return ErrAgentBudget
		}

		if err := q.SetAgentBalance(
			ctx,
			usagedb.SetAgentBalanceParams{UserID: userID, BalanceMicroUsd: balance - charge},
		); err != nil {
			return err
		}

		bill, err = q.SettleAgentBill(ctx, usagedb.SettleAgentBillParams{
			RunID:  runID,
			UserID: userID,
			Charge: pgtype.Int8{
				Int64: charge,
				Valid: true,
			},
			SettlementDigest: digest[:],
			SettlementFacts:  data,
			Certainty:        facts.Certainty,
			Waived:           waived,
		})

		return err
	})

	return billProjection(bill), err
}

// ReconcileExpiredAgent waives unresolved holds after their bounded reconciliation
// period. It survives process restarts; uncertain supplier exposure remains reserved.
func (s *Service) ReconcileExpiredAgent(ctx context.Context) error {
	rows, err := s.queries.ListExpiredAgentBills(ctx)
	if err != nil {
		return err
	}

	for _, row := range rows {
		_, err = s.SettleAgent(ctx, row.UserID, row.RunID, AgentSettlement{
			Certainty:      "unknown",
			EvidenceDigest: sha256.Sum256([]byte("deadline-waiver-v1")),
		})
		if err != nil && !errors.Is(err, ErrAgentBillingIdentity) {
			return err
		}
	}

	return nil
}
