package agent_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

var billingPlan = agent.DurableBillingPlan{ //nolint:gochecknoglobals // read-only test tariff
	RateVersion: "durable-test-v1",
	Rates: usage.AgentRateCard{
		ModelSnapshot: "gpt-mock", InputPerMillion: 150_000, CachedPerMillion: 75_000, OutputPerMillion: 600_000,
	},
}

type billedRun struct {
	fixture

	u     user.User
	run   agent.Run
	epoch int64
}

// newBilledRun prepares a durable run with billing enabled, funding the User unless funded is 0.
func newBilledRun(t *testing.T, config string, funded int64, setup func(fixture)) billedRun {
	t.Helper()

	f := newFixture(t)
	f.runs.SetDurableBilling(f.credits, billingPlan)

	if setup != nil {
		setup(f)
	}

	u := f.newUser(t)
	w := f.newChat(t, u)

	if funded > 0 {
		if err := f.credits.FundAgent(t.Context(), u.ID, uuid.NewString(), funded); err != nil {
			t.Fatal(err)
		}
	}

	key := "billed-" + uuid.NewString()
	request := startRequest(t, "billed task")

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, key, config, request)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.PrepareDurable(t.Context(), u, run.ID, key, request); err != nil {
		t.Fatal(err)
	}

	claim, err := f.runs.ClaimDurable(t.Context(), run.ID, "wf-billed")
	if err != nil {
		t.Fatal(err)
	}

	return billedRun{fixture: f, u: u, run: run, epoch: claim.Epoch}
}

func (b billedRun) bill(t *testing.T) usage.AgentBill {
	t.Helper()

	bill, found, err := b.credits.AgentBill(t.Context(), b.u.ID, b.run.ID)
	if err != nil || !found {
		t.Fatalf("bill found=%v err=%v", found, err)
	}

	return bill
}

func (b billedRun) count(t *testing.T, query string) int {
	t.Helper()

	var n int
	if err := b.pool.QueryRow(t.Context(), query, b.run.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

func finalUsage(input, output int64) ai.Usage {
	return ai.Usage{Certainty: ai.UsageFinal, Input: input, Output: output, InputKnown: true, OutputKnown: true}
}

// Reservation, per-attempt admission and settlement inside durable steps: replays admit nothing
// new, and repeated settlement (a lost acknowledgement, a second closing workflow) charges once.
func TestDurableBillingReservesAdmitsAndSettlesOnce(t *testing.T) {
	b := newBilledRun(t, "mock-v1", 5_000_000, nil)

	if out, err := b.runs.ReserveDurable(t.Context(), b.run.ID, b.epoch); err != nil || out.Terminal {
		t.Fatalf("reserve=%+v err=%v", out, err)
	}

	if _, err := b.runs.ReserveDurable(t.Context(), b.run.ID, b.epoch); err != nil {
		t.Fatalf("replayed reserve: %v", err)
	}

	model := &scriptedModel{testing: t, steps: []func(ai.InvocationRequest) ai.InvocationResult{
		func(ai.InvocationRequest) ai.InvocationResult {
			return ai.InvocationResult{
				Stop: ai.StopToolCalls, Usage: finalUsage(100, 20),
				ToolCalls: []ai.ToolCall{toolCall("c1", "mock.v1.read", `{"key":"alpha"}`)},
			}
		},
		func(ai.InvocationRequest) ai.InvocationResult {
			return ai.InvocationResult{
				Stop:    ai.StopFinal,
				Content: []ai.ContentBlock{{Text: "done"}},
				Usage:   finalUsage(150, 10),
			}
		},
	}}

	if _, err := b.runs.StepDurable(t.Context(), b.run.ID, b.epoch, 1, modelFor(model)); err != nil {
		t.Fatal(err)
	}

	if _, err := b.runs.StepDurable(t.Context(), b.run.ID, b.epoch, 1, modelFor(model)); err != nil {
		t.Fatal(err)
	}

	if _, err := b.runs.DispatchDurable(t.Context(), b.run.ID, b.epoch, 1); err != nil {
		t.Fatal(err)
	}

	if out, err := b.runs.StepDurable(t.Context(), b.run.ID, b.epoch, 2, modelFor(model)); err != nil || !out.Terminal {
		t.Fatalf("final=%+v err=%v", out, err)
	}

	if n := b.count(t, `SELECT count(*) FROM agent_cost_operations WHERE run_id=$1`); n != 2 {
		t.Fatalf("admitted operations=%d", n)
	}

	for range 3 {
		if err := b.runs.SettleDurable(t.Context(), b.run.ID); err != nil {
			t.Fatal(err)
		}
	}

	want, err := usage.MeteredAgentPrice(billingPlan.Rates, usage.AgentMeteredUsage{Input: 250, Output: 30})
	if err != nil {
		t.Fatal(err)
	}

	bill := b.bill(t)
	if bill.Charge == nil || *bill.Charge != want || bill.Certainty != "final" || bill.Waived {
		t.Fatalf("bill=%+v want charge %d", bill, want)
	}

	var balance int64
	if err := b.pool.QueryRow(t.Context(), `SELECT balance_micro_usd FROM agent_balances WHERE user_id=$1`, b.u.ID).
		Scan(&balance); err != nil || balance != 5_000_000-want {
		t.Fatalf("balance=%d err=%v want %d", balance, err, 5_000_000-want)
	}
}

// Without funds the hold is refused before any paid work: the model is never called.
func TestDurableBillingRefusesAnUnaffordableRun(t *testing.T) {
	b := newBilledRun(t, "mock-v1", 0, nil)

	out, err := b.runs.ReserveDurable(t.Context(), b.run.ID, b.epoch)
	if err != nil || !out.Terminal {
		t.Fatalf("reserve=%+v err=%v", out, err)
	}

	run, err := b.runs.Get(t.Context(), b.u, b.run.ID)
	if err != nil || run.Status != "budget_exhausted" || !strings.Contains(string(run.TerminalResult), "billing") {
		t.Fatalf("run=%+v err=%v", run, err)
	}

	if err := b.runs.SettleDurable(t.Context(), b.run.ID); err != nil {
		t.Fatalf("settling an unreserved run: %v", err)
	}
}

// Unknown usage keeps the hold pending for reconciliation; a platform fault is waived.
func TestDurableBillingUnknownUsageStaysPendingAndFaultsAreWaived(t *testing.T) {
	pending := newBilledRun(t, "mock-v1", 5_000_000, nil)
	if _, err := pending.runs.ReserveDurable(t.Context(), pending.run.ID, pending.epoch); err != nil {
		t.Fatal(err)
	}

	model := &scriptedModel{testing: t, steps: []func(ai.InvocationRequest) ai.InvocationResult{
		result(ai.StopFinal, "done without usage"),
	}}
	if out, err := pending.runs.StepDurable(
		t.Context(),
		pending.run.ID,
		pending.epoch,
		1,
		modelFor(model),
	); err != nil ||
		!out.Terminal {
		t.Fatalf("step=%+v err=%v", out, err)
	}

	if err := pending.runs.SettleDurable(t.Context(), pending.run.ID); err != nil {
		t.Fatal(err)
	}

	if bill := pending.bill(t); bill.Charge != nil {
		t.Fatalf("unknown usage settled: %+v", bill)
	}

	fault := newBilledRun(t, "mock-v1", 5_000_000, nil)
	if _, err := fault.runs.ReserveDurable(t.Context(), fault.run.ID, fault.epoch); err != nil {
		t.Fatal(err)
	}

	if err := fault.runs.FinishDurable(t.Context(), fault.run.ID, "incomplete", "durable_activity_failed"); err != nil {
		t.Fatal(err)
	}

	if err := fault.runs.SettleDurable(t.Context(), fault.run.ID); err != nil {
		t.Fatal(err)
	}

	if bill := fault.bill(t); bill.Charge == nil || *bill.Charge != 0 || !bill.Waived {
		t.Fatalf("platform fault bill=%+v", bill)
	}
}

// An approval wait outlasts the quote's five-minute dispatch window. The owner's decision
// extends the window (keyed by the approval), so the post-approval model step is admitted; the
// ceiling is unchanged. Without a decision the lapsed window refuses the next paid step.
func TestDurableApprovalWaitExtendsTheDispatchWindow(t *testing.T) {
	lapse := func(t *testing.T, b billedRun) {
		t.Helper()

		if _, err := b.pool.Exec(t.Context(),
			`UPDATE agent_bills SET reconcile_by = now() + interval '72 hours' - interval '1 second' WHERE run_id=$1`,
			b.run.ID); err != nil {
			t.Fatal(err)
		}
	}

	withBackend := func(f fixture) { f.runs.SetWriteBackend(&ticketBackend{tickets: map[uuid.UUID]string{}}) }

	b := newBilledRun(t, agent.WriteConfig, 5_000_000, withBackend)
	if _, err := b.runs.ReserveDurable(t.Context(), b.run.ID, b.epoch); err != nil {
		t.Fatal(err)
	}

	var seen string

	model := writeModel(t, &seen)

	if _, err := b.runs.StepDurable(t.Context(), b.run.ID, b.epoch, 1, modelFor(model)); err != nil {
		t.Fatal(err)
	}

	if out, err := b.runs.DispatchDurable(t.Context(), b.run.ID, b.epoch, 1); err != nil || out.AwaitApproval.IsZero() {
		t.Fatalf("dispatch=%+v err=%v", out, err)
	}

	ceiling := b.bill(t).Ceiling

	lapse(t, b)

	approvals, err := b.runs.ListApprovals(t.Context(), b.u, b.run.ID)
	if err != nil || len(approvals) != 1 {
		t.Fatalf("approvals=%+v err=%v", approvals, err)
	}

	if _, err := b.runs.DecideApproval(
		t.Context(),
		b.u,
		b.run.ID,
		approvals[0].ID,
		true,
		approvals[0].ArgumentDigest,
	); err != nil {
		t.Fatal(err)
	}

	if out, err := b.runs.DispatchDurable(t.Context(), b.run.ID, b.epoch, 1); err != nil || out.Terminal {
		t.Fatalf("dispatch after decision=%+v err=%v", out, err)
	}

	if out, err := b.runs.StepDurable(t.Context(), b.run.ID, b.epoch, 2, modelFor(model)); err != nil || !out.Terminal {
		t.Fatalf("post-approval step=%+v err=%v", out, err)
	}

	run, err := b.runs.Get(t.Context(), b.u, b.run.ID)
	if err != nil || run.Status != "succeeded" || model.calls != 2 {
		t.Fatalf("run=%s result=%s calls=%d err=%v", run.Status, run.TerminalResult, model.calls, err)
	}

	if bill := b.bill(t); bill.Ceiling != ceiling ||
		b.count(t, `SELECT count(*) FROM agent_bill_extensions WHERE run_id=$1`) != 1 {
		t.Fatalf(
			"bill=%+v extensions=%d",
			bill,
			b.count(t, `SELECT count(*) FROM agent_bill_extensions WHERE run_id=$1`),
		)
	}

	// Control: the same lapse with no decision refuses the next paid step explicitly.
	c := newBilledRun(t, "mock-v1", 5_000_000, nil)
	if _, err := c.runs.ReserveDurable(t.Context(), c.run.ID, c.epoch); err != nil {
		t.Fatal(err)
	}

	lapse(t, c)

	idle := &scriptedModel{testing: t}
	if out, err := c.runs.StepDurable(t.Context(), c.run.ID, c.epoch, 1, modelFor(idle)); err != nil || !out.Terminal ||
		idle.calls != 0 {
		t.Fatalf("lapsed step=%+v calls=%d err=%v", out, idle.calls, err)
	}

	if run, _ := c.runs.Get(t.Context(), c.u, c.run.ID); run.Status != "budget_exhausted" {
		t.Fatalf("lapsed run=%s %s", run.Status, run.TerminalResult)
	}
}

// A billed deployment refuses a paid model for a run prepared before billing was enabled.
func TestDurableBillingRefusesUnquotedPaidRuns(t *testing.T) {
	d := newDurable(t, "unquoted")
	d.runs.SetDurableBilling(d.credits, billingPlan)

	claim, err := d.runs.ClaimDurable(t.Context(), d.run.ID, "wf-unquoted")
	if err != nil {
		t.Fatal(err)
	}

	paid := &scriptedModel{testing: t}
	if out, err := d.runs.StepDurable(
		t.Context(),
		d.run.ID,
		claim.Epoch,
		1,
		modelFor(paid),
	); err != nil ||
		!out.Terminal ||
		paid.calls != 0 {
		t.Fatalf("step=%+v calls=%d err=%v", out, paid.calls, err)
	}

	if run := d.status(
		t,
	); run.Status != "failed" ||
		!strings.Contains(string(run.TerminalResult), "billing_unavailable") {
		t.Fatalf("run=%s %s", run.Status, run.TerminalResult)
	}
}
