package durable_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func (e env) billed(t *testing.T) *usage.Service {
	t.Helper()

	credits := usage.NewService(e.pool)
	e.runs.SetDurableBilling(credits, agent.DurableBillingPlan{
		RateVersion: "durable-test-v1",
		Rates: usage.AgentRateCard{
			ModelSnapshot:    "scripted",
			InputPerMillion:  150_000,
			OutputPerMillion: 600_000,
		},
	})

	return credits
}

func (env) fund(t *testing.T, credits *usage.Service, u user.User) {
	t.Helper()

	if err := credits.FundAgent(t.Context(), u.ID, uuid.NewString(), 5_000_000); err != nil {
		t.Fatal(err)
	}
}

func (env) charge(t *testing.T, credits *usage.Service, u user.User, runID uuid.UUID) usage.AgentBill {
	t.Helper()

	bill, found, err := credits.AgentBill(t.Context(), u.ID, runID)
	if err != nil || !found {
		t.Fatalf("bill found=%v err=%v", found, err)
	}

	return bill
}

// A billed durable run on real Temporal reserves before the first model call and settles once
// when the workflow closes; settling again (a retried activity, the reconciler) changes nothing.
func TestBilledDurableRunSettlesOnce(t *testing.T) {
	e := newEnv(t)
	credits := e.billed(t)
	u, run := e.prepared(t, "task", "one")
	e.fund(t, credits, u)

	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{Runs: e.runs, ModelFor: agent.ScriptedModelFor})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" {
		t.Fatalf("status=%s", got)
	}

	bill := e.charge(t, credits, u, run.ID)
	if bill.Charge == nil || bill.Certainty != "final" {
		t.Fatalf("bill=%+v", bill)
	}

	if err := e.runs.SettleDurable(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	if again := e.charge(t, credits, u, run.ID); *again.Charge != *bill.Charge {
		t.Fatalf("second settlement changed the charge: %d -> %d", *bill.Charge, *again.Charge)
	}

	if n := e.count(t, `SELECT count(*) FROM agent_cost_operations WHERE run_id=$1`, run.ID); n != 2 {
		t.Fatalf("admitted operations=%d", n)
	}

	if n := e.count(
		t,
		`SELECT 5000000 - balance_micro_usd FROM agent_balances WHERE user_id=$1`,
		u.ID,
	); int64(
		n,
	) != *bill.Charge {
		t.Fatalf("debited=%d charge=%d", n, *bill.Charge)
	}

	e.replay(t, run.ID.String())
}

// The worker stops during a billed model call. The retry on another worker is admitted as a new
// operation within the hold; the lost attempt's usage is unknown, so the bill stays pending for
// reconciliation instead of charging a guess, and nothing is settled twice.
func TestBilledWorkerLossKeepsUnknownUsagePending(t *testing.T) {
	e := newEnv(t)
	credits := e.billed(t)
	u, run := e.prepared(t, "task", "zero")
	e.fund(t, credits, u)

	first := &blockingModel{entered: make(chan struct{})}
	stopFirst := e.worker(t, durable.WorkerOptions{StopTimeout: 100 * time.Millisecond}, nil, &durable.AgentActivities{
		Runs: e.runs, ModelFor: func([]byte) (ai.InvocationModel, error) { return first, nil },
	})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	select {
	case <-first.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("first worker never invoked the model")
	}

	stopFirst()

	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{Runs: e.runs, ModelFor: agent.ScriptedModelFor})
	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" {
		t.Fatalf("status=%s", got)
	}

	if bill := e.charge(t, credits, u, run.ID); bill.Charge != nil {
		t.Fatalf("unknown usage was charged: %+v", bill)
	}

	if n := e.count(t, `SELECT count(*) FROM agent_cost_operations WHERE run_id=$1`, run.ID); n != 2 {
		t.Fatalf("admitted operations=%d", n)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	if err := e.runs.SettleDurable(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
}
