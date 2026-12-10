package agent_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type durableFixture struct {
	fixture

	u   user.User
	run agent.Run
}

func newDurable(t *testing.T, key string) durableFixture {
	t.Helper()

	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	run := startRun(t, f, u, w.ChatID, key, "durable task")

	if _, err := f.runs.PrepareDurable(t.Context(), u, run.ID, key, startRequest(t, "durable task")); err != nil {
		t.Fatalf("PrepareDurable: %v", err)
	}

	return durableFixture{fixture: f, u: u, run: run}
}

func modelFor(m ai.InvocationModel) func([]byte) (ai.InvocationModel, error) {
	return func([]byte) (ai.InvocationModel, error) { return m, nil }
}

func (d durableFixture) status(t *testing.T) agent.Run {
	t.Helper()

	run, err := d.runs.Get(t.Context(), d.u, d.run.ID)
	if err != nil {
		t.Fatal(err)
	}

	return run
}

func TestDurableStepDispatchFinalizeAndReplay(t *testing.T) {
	d := newDurable(t, "durable-one")
	model := &scriptedModel{testing: t, steps: []func(ai.InvocationRequest) ai.InvocationResult{
		result(ai.StopToolCalls, "", toolCall("call-1", "mock.v1.read", `{"key":"alpha"}`)),
		func(request ai.InvocationRequest) ai.InvocationResult {
			if len(request.Messages) != 3 || request.Messages[2].ToolResult == nil {
				t.Fatalf("context not rebuilt from committed records: %+v", request.Messages)
			}

			return ai.InvocationResult{
				Stop:    ai.StopFinal,
				Content: []ai.ContentBlock{{Text: "done"}},
				Usage:   ai.Usage{Certainty: ai.UsageFinal},
			}
		},
	}}

	claim, err := d.runs.ClaimDurable(t.Context(), d.run.ID, "wf-1")
	if err != nil || claim.Epoch != 1 || claim.MaxSteps < 2 {
		t.Fatalf("claim=%+v err=%v", claim, err)
	}

	step, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 1, modelFor(model))
	if err != nil || step.Terminal || step.Calls != 1 {
		t.Fatalf("step 1=%+v err=%v", step, err)
	}

	// A lost acknowledgement retries the step: the committed result replays without a model call.
	again, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 1, modelFor(model))
	if err != nil || again != step || model.calls != 1 {
		t.Fatalf("replay=%+v calls=%d err=%v", again, model.calls, err)
	}

	for range 2 {
		if out, err := d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1); err != nil || out.Terminal {
			t.Fatalf("dispatch=%+v err=%v", out, err)
		}
	}

	final, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 2, modelFor(model))
	if err != nil || !final.Terminal || model.calls != 2 {
		t.Fatalf("final=%+v calls=%d err=%v", final, model.calls, err)
	}

	if got := d.status(t); got.Status != "succeeded" {
		t.Fatalf("status=%s", got.Status)
	}

	if _, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 2, modelFor(model)); !errors.Is(
		err, agent.ErrRunTerminal,
	) {
		t.Fatalf("terminal replay err=%v", err)
	}

	var messages int
	if err := d.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, d.run.ChatID,
	).Scan(&messages); err != nil || messages != 1 {
		t.Fatalf("published messages=%d err=%v", messages, err)
	}
}

func TestDurableClaimFencesStaleEpochAndRequestOwner(t *testing.T) {
	d := newDurable(t, "durable-fence")

	first, err := d.runs.ClaimDurable(t.Context(), d.run.ID, "wf-a")
	if err != nil {
		t.Fatal(err)
	}

	second, err := d.runs.ClaimDurable(t.Context(), d.run.ID, "wf-b")
	if err != nil || second.Epoch != first.Epoch+1 {
		t.Fatalf("second=%+v err=%v", second, err)
	}

	model := &scriptedModel{testing: t}
	if _, err := d.runs.StepDurable(t.Context(), d.run.ID, first.Epoch, 1, modelFor(model)); !errors.Is(
		err, agent.ErrDurableEpoch,
	) || model.calls != 0 {
		t.Fatalf("stale epoch err=%v calls=%d", err, model.calls)
	}

	// The request-owned path cannot execute a durably claimed run.
	got, err := d.runs.Execute(t.Context(), d.u, d.run.ID, "durable-fence", startRequest(t, "durable task"), model)
	if err != nil || got.Status != "running" || model.calls != 0 {
		t.Fatalf("request execute run=%+v err=%v calls=%d", got, err, model.calls)
	}

	// A run claimed by a request first can never become durable.
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	run := startRun(t, f, u, w.ChatID, "owned", "task")

	blocking := waitForCancelModel{entered: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		_, _ = f.runs.Execute(ctx, u, run.ID, "owned", startRequest(t, "task"), blocking)
	}()

	<-blocking.entered

	if _, err := f.runs.PrepareDurable(t.Context(), u, run.ID, "owned", startRequest(t, "task")); !errors.Is(
		err, agent.ErrInvalidRequest,
	) {
		t.Fatalf("prepare after request claim err=%v", err)
	}

	cancel()
	<-done
}

type countingModel struct {
	calls atomic.Int32
	inner func(ai.InvocationRequest) ai.InvocationResult
}

func (m *countingModel) Invoke(_ context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
	m.calls.Add(1)

	out := m.inner(r)
	out.InvocationID, out.AttemptID = r.InvocationID, r.AttemptID

	return out, nil
}

func TestDurableUnknownAttemptIsBoundedNotSuccess(t *testing.T) {
	d := newDurable(t, "durable-unknown")

	claim, err := d.runs.ClaimDurable(t.Context(), d.run.ID, "wf")
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a worker that committed "started" and crashed before recording a result.
	if _, err := d.pool.Exec(t.Context(), `INSERT INTO agent_durable_attempts
		(run_id, attempt_id, step_number, epoch, state) VALUES ($1, $2, 1, $3, 'started')`,
		d.run.ID, uuid.New(), claim.Epoch); err != nil {
		t.Fatal(err)
	}

	model := &countingModel{inner: result(ai.StopFinal, "after unknown")}

	out, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 1, modelFor(model))
	if err != nil || !out.Terminal || model.calls.Load() != 1 {
		t.Fatalf("retry after unknown=%+v calls=%d err=%v", out, model.calls.Load(), err)
	}

	var states []string

	rows, err := d.pool.Query(t.Context(),
		`SELECT state FROM agent_durable_attempts WHERE run_id = $1 ORDER BY created_at`, d.run.ID)
	if err != nil {
		t.Fatal(err)
	}

	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}

		states = append(states, s)
	}

	rows.Close()

	if len(states) != 2 || states[0] != "unknown" || states[1] != "recorded" {
		t.Fatalf("attempt states=%v", states)
	}

	// Two unknown attempts exhaust the step: the run ends incomplete without a third call.
	e := newDurable(t, "durable-unknown-2")

	claim, err = e.runs.ClaimDurable(t.Context(), e.run.ID, "wf")
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if _, err := e.pool.Exec(t.Context(), `INSERT INTO agent_durable_attempts
			(run_id, attempt_id, step_number, epoch, state) VALUES ($1, $2, 1, $3, 'started')`,
			e.run.ID, uuid.New(), claim.Epoch); err != nil {
			t.Fatal(err)
		}
	}

	model = &countingModel{inner: result(ai.StopFinal, "never")}

	out, err = e.runs.StepDurable(t.Context(), e.run.ID, claim.Epoch, 1, modelFor(model))
	if err != nil || !out.Terminal || model.calls.Load() != 0 || e.status(t).Status != "incomplete" {
		t.Fatalf("exhausted=%+v calls=%d status=%s err=%v", out, model.calls.Load(), e.status(t).Status, err)
	}
}

func TestDurableDispatchReservedWithoutResultIsUnknownEffect(t *testing.T) {
	d := newDurable(t, "durable-effect")

	claim, err := d.runs.ClaimDurable(t.Context(), d.run.ID, "wf")
	if err != nil {
		t.Fatal(err)
	}

	model := &countingModel{inner: result(ai.StopToolCalls, "", toolCall("c1", "mock.v1.read", `{"key":"alpha"}`))}
	if _, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 1, modelFor(model)); err != nil {
		t.Fatal(err)
	}

	if _, err := d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1); err != nil {
		t.Fatal(err)
	}

	// Simulate a crash after admission but before the result commit: only the reservation remains.
	if _, err := d.pool.Exec(t.Context(),
		`UPDATE agent_tool_executions SET state = 'reserved', result = NULL WHERE run_id = $1`, d.run.ID); err != nil {
		t.Fatal(err)
	}

	// mock.v1.read is a safe_read: the lost reservation is reclaimed once and re-executed.
	out, err := d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1)
	if err != nil || out.Terminal || d.status(t).Status != "running" {
		t.Fatalf("reclaimed dispatch=%+v status=%s err=%v", out, d.status(t).Status, err)
	}

	var completed, reclaims int

	_ = d.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_tool_executions
		WHERE run_id = $1 AND state = 'completed'`, d.run.ID).Scan(&completed)
	_ = d.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_durable_tool_reclaims WHERE run_id = $1`,
		d.run.ID).Scan(&reclaims)

	if completed != 1 || reclaims != 1 {
		t.Fatalf("completed=%d reclaims=%d", completed, reclaims)
	}

	// A second loss of the same call is never reclaimed again: the effect stays unknown.
	if _, err := d.pool.Exec(t.Context(),
		`UPDATE agent_tool_executions SET state = 'reserved', result = NULL WHERE run_id = $1`, d.run.ID); err != nil {
		t.Fatal(err)
	}

	out, err = d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1)
	if err != nil || !out.Terminal || d.status(t).Status != "incomplete" {
		t.Fatalf("dispatch=%+v status=%s err=%v", out, d.status(t).Status, err)
	}
}

func TestDurablePrepareRejectsChangedRequest(t *testing.T) {
	d := newDurable(t, "durable-prepare")

	if _, err := d.runs.PrepareDurable(t.Context(), d.u, d.run.ID, "durable-prepare",
		startRequest(t, "durable task")); err != nil {
		t.Fatalf("idempotent prepare: %v", err)
	}

	if _, err := d.runs.PrepareDurable(t.Context(), d.u, d.run.ID, "durable-prepare",
		startRequest(t, "other")); err == nil {
		t.Fatal("changed request accepted")
	}

	other := d.newUser(t)
	if _, err := d.runs.PrepareDurable(t.Context(), other, d.run.ID, "durable-prepare",
		startRequest(t, "durable task")); !errors.Is(err, agent.ErrRunNotFound) {
		t.Fatalf("foreign prepare err=%v", err)
	}
}

// A transient database error while recording a durable step must be retried, never recorded as a
// terminal failure. A trigger fails the first attempt insert once (sequences are not rolled back).
func TestDurableTransientRecordFailureRetries(t *testing.T) {
	d := newDurable(t, "durable-transient")

	if _, err := d.pool.Exec(t.Context(), `
		CREATE SEQUENCE inject_attempt_failure;
		CREATE FUNCTION inject_attempt_failure() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('inject_attempt_failure') = 1 THEN RAISE EXCEPTION 'injected transient failure'; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER inject_attempt_failure BEFORE INSERT ON agent_attempts
			FOR EACH ROW EXECUTE FUNCTION inject_attempt_failure();`); err != nil {
		t.Fatal(err)
	}

	claim, err := d.runs.ClaimDurable(t.Context(), d.run.ID, "wf")
	if err != nil {
		t.Fatal(err)
	}

	model := &countingModel{inner: result(ai.StopFinal, "answer")}

	if _, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 1, modelFor(model)); err == nil {
		t.Fatal("injected failure was not surfaced for retry")
	}

	if got := d.status(t); got.Status != "running" {
		t.Fatalf("transient failure recorded terminal %s", got.Status)
	}

	out, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 1, modelFor(model))
	if err != nil || !out.Terminal || d.status(t).Status != "succeeded" || model.calls.Load() != 2 {
		t.Fatalf("retry=%+v status=%s calls=%d err=%v", out, d.status(t).Status, model.calls.Load(), err)
	}
}
