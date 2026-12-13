package usage_test

import (
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// An approval wait may extend a hold's dispatch window, keyed by the decision, within one quote
// window from now, 30 minutes from the hold and four extensions. Ceiling and prices never change,
// and a settled bill cannot be extended.
func TestExtendAgentDispatchIsBoundedAndIdempotent(t *testing.T) {
	pool := databasetest.New(t)
	service := usage.NewService(pool)
	u := newUser(t, pool, user.PlanFree)

	if err := service.FundAgent(t.Context(), u.ID, uuid.NewString(), 5_000_000); err != nil {
		t.Fatal(err)
	}

	quote := usage.AgentQuote{
		Rates:  usage.AgentRateCard{ModelSnapshot: "fixture-v1", InputPerMillion: 100, OutputPerMillion: 100},
		UserID: u.ID, RunID: uuid.New(), Fingerprint: sha256.Sum256([]byte("quote")), RateVersion: "fixture-v1",
		Ceiling: 10_000, SupplierCeiling: 10_000,
		ExpiresAt: time.Now().Add(time.Minute), LastDispatchBy: time.Now().Add(time.Minute),
	}
	if _, err := service.ReserveAgent(t.Context(), quote); err != nil {
		t.Fatal(err)
	}

	// The window has lapsed: no new paid operation is admitted.
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE agent_bills SET reconcile_by = now() + interval '72 hours' - interval '1 second',
		created_at = now() - interval '6 minutes' WHERE run_id = $1`,
		quote.RunID,
	); err != nil {
		t.Fatal(err)
	}

	operation := func() usage.AgentOperation {
		return usage.AgentOperation{ID: uuid.New(), Digest: sha256.Sum256([]byte(uuid.NewString())), CustomerMax: 10}
	}

	if _, err := service.AdmitAgentOperation(
		t.Context(),
		u.ID,
		quote.RunID,
		operation(),
	); !errors.Is(
		err,
		usage.ErrAgentBudget,
	) {
		t.Fatalf("lapsed window admitted work: %v", err)
	}

	decision := uuid.New()
	until := time.Now().Add(4 * time.Minute)

	granted, err := service.ExtendAgentDispatch(t.Context(), u.ID, quote.RunID, decision, until)
	if err != nil || granted.Sub(until).Abs() > time.Millisecond {
		t.Fatalf("extension=%v err=%v", granted, err)
	}

	if again, err := service.ExtendAgentDispatch(t.Context(), u.ID, quote.RunID, decision,
		time.Now().Add(time.Minute)); err != nil || !again.Equal(granted) {
		t.Fatalf("replayed extension=%v err=%v", again, err)
	}

	if _, err := service.AdmitAgentOperation(t.Context(), u.ID, quote.RunID, operation()); err != nil {
		t.Fatalf("extended window refused work: %v", err)
	}

	for name, at := range map[string]time.Time{
		"past":            time.Now().Add(-time.Second),
		"beyond a window": time.Now().Add(usage.AgentQuoteWindow + time.Minute),
	} {
		if _, err := service.ExtendAgentDispatch(
			t.Context(),
			u.ID,
			quote.RunID,
			uuid.New(),
			at,
		); !errors.Is(
			err,
			usage.ErrAgentBudget,
		) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}

	if _, err := pool.Exec(
		t.Context(),
		`UPDATE agent_bills SET created_at = now() - interval '28 minutes' WHERE run_id = $1`,
		quote.RunID,
	); err != nil {
		t.Fatal(err)
	}

	if _, err := service.ExtendAgentDispatch(t.Context(), u.ID, quote.RunID, uuid.New(),
		time.Now().Add(3*time.Minute)); !errors.Is(err, usage.ErrAgentBudget) {
		t.Fatalf("extension past the 30-minute bound accepted: %v", err)
	}

	if _, err := pool.Exec(
		t.Context(),
		`UPDATE agent_bills SET created_at = now() WHERE run_id = $1`,
		quote.RunID,
	); err != nil {
		t.Fatal(err)
	}

	for range usage.AgentMaxDispatchExtensions - 1 {
		if _, err := service.ExtendAgentDispatch(
			t.Context(),
			u.ID,
			quote.RunID,
			uuid.New(),
			time.Now().Add(time.Minute),
		); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := service.ExtendAgentDispatch(t.Context(), u.ID, quote.RunID, uuid.New(),
		time.Now().Add(time.Minute)); !errors.Is(err, usage.ErrAgentBudget) {
		t.Fatalf("fifth extension accepted: %v", err)
	}

	bill, found, err := service.AgentBill(t.Context(), u.ID, quote.RunID)
	if err != nil || !found || bill.Ceiling != quote.Ceiling || bill.Rates != quote.Rates {
		t.Fatalf("bill=%+v found=%v err=%v", bill, found, err)
	}

	if _, err := service.SettleAgent(t.Context(), u.ID, quote.RunID, usage.AgentSettlement{
		Certainty: "final", Usage: &usage.AgentMeteredUsage{}, EvidenceDigest: sha256.Sum256([]byte("settle")),
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := service.ExtendAgentDispatch(t.Context(), u.ID, quote.RunID, uuid.New(),
		time.Now().Add(time.Minute)); !errors.Is(err, usage.ErrAgentBudget) {
		t.Fatalf("settled bill extended: %v", err)
	}
}
