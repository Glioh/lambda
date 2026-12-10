//nolint:wsl_v5 // Keep concurrency setup and financial assertions together.
package usage_test

import (
	"crypto/sha256"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func TestAgentBillingConcurrentFundingReservationSettlement(t *testing.T) {
	pool := databasetest.New(t)
	service := usage.NewService(pool)
	u := newUser(t, pool, user.PlanFree)
	parallel := func(fn func() error) {
		t.Helper()
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				if err := fn(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
	payment := uuid.NewString()
	parallel(func() error { return service.FundAgent(t.Context(), u.ID, payment, 5_000_000) })
	quote := usage.AgentQuote{
		Rates: usage.AgentRateCard{
			ModelSnapshot:    "fixture-v1",
			InputPerMillion:  2_000_000,
			CachedPerMillion: 500_000,
			OutputPerMillion: 8_000_000,
			SandboxPerSecond: 30,
		},
		UserID:          u.ID,
		RunID:           uuid.New(),
		Fingerprint:     sha256.Sum256([]byte("confirmed quote")),
		RateVersion:     "fixture-v1",
		Ceiling:         250_000,
		SupplierCeiling: 200_000,
		ExpiresAt:       time.Now().Add(time.Minute),
		LastDispatchBy:  time.Now().Add(time.Minute),
	}
	parallel(func() error { _, err := service.ReserveAgent(t.Context(), quote); return err })
	operation := usage.AgentOperation{
		ID:          uuid.New(),
		Digest:      sha256.Sum256([]byte("attempt-1")),
		CustomerMax: 200_000,
		SupplierMax: 160_000,
	}
	if replay, err := service.AdmitAgentOperation(t.Context(), u.ID, quote.RunID, operation); err != nil || replay {
		t.Fatalf("operation admission: %v %v", replay, err)
	}
	parallel(func() error {
		replay, err := service.AdmitAgentOperation(t.Context(), u.ID, quote.RunID, operation)
		if !replay && err == nil {
			return errors.New("duplicate operation admitted as new work")
		}
		return err
	})
	operation.ID = uuid.New()
	if _, err := service.AdmitAgentOperation(
		t.Context(),
		u.ID,
		quote.RunID,
		operation,
	); !errors.Is(
		err,
		usage.ErrAgentBudget,
	) {
		t.Fatalf("operation overspend: %v", err)
	}
	next := quote
	next.RunID = uuid.New()
	if _, err := service.ReserveAgent(t.Context(), next); !errors.Is(err, usage.ErrAgentBudget) {
		t.Fatalf("overlap: %v", err)
	}
	changed := quote
	changed.Ceiling++
	if _, err := service.ReserveAgent(t.Context(), changed); !errors.Is(err, usage.ErrAgentBillingIdentity) {
		t.Fatalf("changed quote: %v", err)
	}
	facts := usage.AgentSettlement{
		Usage: &usage.AgentMeteredUsage{
			Input:               3000,
			CachedInput:         1000,
			Output:              500,
			SandboxMilliseconds: 60_000,
		},
		Total:          12_875,
		Certainty:      "final",
		EvidenceDigest: sha256.Sum256([]byte("unique committed usage")),
	}
	parallel(func() error { _, err := service.SettleAgent(t.Context(), u.ID, quote.RunID, facts); return err })
	// Reconstruct the owner to model reconciliation after a lost acknowledgement/restart.
	if _, err := usage.NewService(pool).SettleAgent(t.Context(), u.ID, quote.RunID, facts); err != nil {
		t.Fatal(err)
	}
	var balance int64
	if err := pool.QueryRow(t.Context(), `SELECT balance_micro_usd FROM agent_balances WHERE user_id=$1`, u.ID).
		Scan(&balance); err != nil {
		t.Fatal(err)
	}
	if balance != 5_000_000-12_875 {
		t.Fatalf("duplicate funding/charge: %d", balance)
	}
	facts.Total++
	if _, err := service.SettleAgent(
		t.Context(),
		u.ID,
		quote.RunID,
		facts,
	); !errors.Is(
		err,
		usage.ErrAgentBillingIdentity,
	) {
		t.Fatalf("changed settlement: %v", err)
	}
	// Financial records have no Chat/run FK: deleting product content cannot erase a debit.
	var count int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_bills WHERE run_id=$1`, quote.RunID).
		Scan(&count); err != nil ||
		count != 1 {
		t.Fatalf("receipt: %d %v", count, err)
	}
}

func TestAgentBillingUnknownUsageDeadlineAndFaultWaiver(t *testing.T) {
	pool := databasetest.New(t)
	service := usage.NewService(pool)
	u := newUser(t, pool, user.PlanFree)
	if err := service.FundAgent(t.Context(), u.ID, uuid.NewString(), 5_000_000); err != nil {
		t.Fatal(err)
	}
	quote := usage.AgentQuote{
		Rates:  usage.AgentRateCard{ModelSnapshot: "fixture-v1"},
		UserID: u.ID, RunID: uuid.New(), Fingerprint: sha256.Sum256([]byte("quote")), RateVersion: "fixture-v1",
		Ceiling: 250_000, ExpiresAt: time.Now().Add(time.Minute), LastDispatchBy: time.Now().Add(time.Minute),
	}
	if _, err := service.ReserveAgent(t.Context(), quote); err != nil {
		t.Fatal(err)
	}
	facts := usage.AgentSettlement{Certainty: "unknown", EvidenceDigest: sha256.Sum256([]byte("missing usage"))}
	pending, err := service.SettleAgent(t.Context(), u.ID, quote.RunID, facts)
	if err != nil || pending.Charge != nil {
		t.Fatalf("unknown became zero: %+v %v", pending, err)
	}
	// A UTC boundary never drops outstanding holds from admission.
	if _, err = pool.Exec(
		t.Context(),
		`UPDATE agent_bills SET created_at=now()-interval '40 days',reconcile_by=now()-interval '1 second' WHERE run_id=$1`,
		quote.RunID,
	); err != nil {
		t.Fatal(err)
	}
	next := quote
	next.RunID = uuid.New()
	if _, err = service.ReserveAgent(t.Context(), next); !errors.Is(err, usage.ErrAgentBudget) {
		t.Fatalf("old hold released at UTC boundary: %v", err)
	}
	if err = service.ReconcileExpiredAgent(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err = service.ReserveAgent(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	facts = usage.AgentSettlement{
		Total:          4000,
		Certainty:      "final",
		PlatformFault:  true,
		EvidenceDigest: sha256.Sum256([]byte("bridge fault")),
	}
	bill, err := service.SettleAgent(t.Context(), u.ID, next.RunID, facts)
	if err != nil || bill.Charge == nil || *bill.Charge != 0 || !bill.Waived {
		t.Fatalf("fault billed: %+v %v", bill, err)
	}
}

func TestAgentPriceExamples(t *testing.T) {
	if got, err := usage.AgentFractionalPrice(1, 3); err != nil || got != 1 {
		t.Fatalf("fractional rounding: %d %v", got, err)
	}
	for reference, want := range map[int64]int64{10_300: 12_875, 3600: 4500, 8500: 10_625, 1: 2, 0: 0} {
		got, err := usage.AgentPrice(reference)
		if err != nil || got != want {
			t.Fatalf("%d: %d %v", reference, got, err)
		}
	}
}

func TestAgentBillingDailyCeilingSurvivesTopUp(t *testing.T) {
	pool := databasetest.New(t)
	service := usage.NewService(pool)
	u := newUser(t, pool, user.PlanFree)
	rates := usage.AgentRateCard{ModelSnapshot: "fixture-v1", InputPerMillion: 800_000_000}
	if err := service.FundAgent(t.Context(), u.ID, uuid.NewString(), 5_000_000); err != nil {
		t.Fatal(err)
	}
	quote := usage.AgentQuote{
		UserID: u.ID, Rates: rates, Fingerprint: sha256.Sum256([]byte("quote")), RateVersion: "fixture-v1",
		Ceiling: 1_000_000, ExpiresAt: time.Now().Add(time.Minute), LastDispatchBy: time.Now().Add(time.Minute),
	}
	for range 5 {
		quote.RunID = uuid.New()
		if _, err := service.ReserveAgent(t.Context(), quote); err != nil {
			t.Fatal(err)
		}
		_, err := service.SettleAgent(t.Context(), u.ID, quote.RunID, usage.AgentSettlement{
			Total: 1_000_000, Certainty: "final",
			Usage: &usage.AgentMeteredUsage{Input: 1000}, EvidenceDigest: sha256.Sum256([]byte("final usage")),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := service.FundAgent(t.Context(), u.ID, uuid.NewString(), 5_000_000); err != nil {
		t.Fatal(err)
	}
	quote.RunID = uuid.New()
	if _, err := service.ReserveAgent(t.Context(), quote); !errors.Is(err, usage.ErrAgentBudget) {
		t.Fatalf("top-up bypassed daily ceiling: %v", err)
	}
}
