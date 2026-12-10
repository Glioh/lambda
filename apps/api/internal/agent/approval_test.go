package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
)

// ticketBackend is an idempotent mock tracker: a repeated key returns the original ticket.
type ticketBackend struct {
	mu      sync.Mutex
	tickets map[uuid.UUID]string
	calls   int
}

func (b *ticketBackend) Write(_ context.Context, key, _ uuid.UUID, _ json.RawMessage) (json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.calls++

	id, ok := b.tickets[key]
	if !ok {
		id = "T-" + key.String()[:8]
		b.tickets[key] = id
	}

	return json.Marshal(map[string]string{"id": id})
}

func (b *ticketBackend) effects() int {
	b.mu.Lock()
	defer b.mu.Unlock()

	return len(b.tickets)
}

func newWriteRun(t *testing.T, key string) (durableFixture, *ticketBackend, agent.DurableClaim) {
	t.Helper()

	f := newFixture(t)
	backend := &ticketBackend{tickets: map[uuid.UUID]string{}}
	f.runs.SetWriteBackend(backend)

	u := f.newUser(t)
	w := f.newChat(t, u)

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, key, agent.WriteConfig, startRequest(t, "file a ticket"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.PrepareDurable(t.Context(), u, run.ID, key, startRequest(t, "file a ticket")); err != nil {
		t.Fatal(err)
	}

	claim, err := f.runs.ClaimDurable(t.Context(), run.ID, "wf")
	if err != nil {
		t.Fatal(err)
	}

	return durableFixture{fixture: f, u: u, run: run}, backend, claim
}

func writeModel(t *testing.T, sawResult *string) *scriptedModel {
	t.Helper()

	return &scriptedModel{testing: t, steps: []func(ai.InvocationRequest) ai.InvocationResult{
		result(ai.StopToolCalls, "", toolCall("w1", "mock.v1.write", `{"title":"Disk full"}`)),
		func(r ai.InvocationRequest) ai.InvocationResult {
			last := r.Messages[len(r.Messages)-1]
			if last.ToolResult != nil {
				*sawResult = string(last.ToolResult.Value)
			}

			return ai.InvocationResult{Stop: ai.StopFinal, Content: []ai.ContentBlock{{Text: "done"}}}
		},
	}}
}

func TestApprovalGatesWriteAndConsumesOnce(t *testing.T) {
	d, backend, claim := newWriteRun(t, "approve")

	var seen string

	model := writeModel(t, &seen)

	if _, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 1, modelFor(model)); err != nil {
		t.Fatal(err)
	}

	out, err := d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1)
	if err != nil || out.AwaitApproval.IsZero() || backend.calls != 0 {
		t.Fatalf("dispatch before approval=%+v calls=%d err=%v", out, backend.calls, err)
	}

	approvals, err := d.runs.ListApprovals(t.Context(), d.u, d.run.ID)
	if err != nil || len(approvals) != 1 || approvals[0].State != "pending" ||
		approvals[0].ToolName != "mock.v1.write" {
		t.Fatalf("approvals=%+v err=%v", approvals, err)
	}

	a := approvals[0]

	if _, err := d.runs.DecideApproval(t.Context(), d.u, d.run.ID, a.ID, true, "00"); !errors.Is(
		err, agent.ErrApprovalMismatch,
	) {
		t.Fatalf("wrong digest err=%v", err)
	}

	other := d.newUser(t)
	if _, err := d.runs.DecideApproval(t.Context(), other, d.run.ID, a.ID, true, a.ArgumentDigest); !errors.Is(
		err, agent.ErrRunNotFound,
	) {
		t.Fatalf("foreign decision err=%v", err)
	}

	if _, err := d.runs.DecideApproval(t.Context(), d.u, d.run.ID, a.ID, true, a.ArgumentDigest); err != nil {
		t.Fatal(err)
	}

	if _, err := d.runs.DecideApproval(t.Context(), d.u, d.run.ID, a.ID, false, a.ArgumentDigest); !errors.Is(
		err, agent.ErrApprovalUnavailable,
	) {
		t.Fatalf("second decision err=%v", err)
	}

	for range 2 {
		if out, err := d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1); err != nil || out.Terminal ||
			!out.AwaitApproval.IsZero() {
			t.Fatalf("approved dispatch=%+v err=%v", out, err)
		}
	}

	if backend.calls != 1 || backend.effects() != 1 {
		t.Fatalf("backend calls=%d effects=%d", backend.calls, backend.effects())
	}

	if final, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 2, modelFor(model)); err != nil ||
		!final.Terminal || d.status(t).Status != "succeeded" {
		t.Fatalf("final=%+v status=%s err=%v", final, d.status(t).Status, err)
	}

	var ticket struct {
		ID string `json:"id"`
	}
	if json.Unmarshal([]byte(seen), &ticket) != nil || ticket.ID == "" {
		t.Fatalf("model saw %q", seen)
	}
}

func TestApprovalDenialAndExpiryAreExplicitResults(t *testing.T) {
	for _, tc := range []struct{ name, want string }{{"deny", "denied"}, {"expire", "expired"}} {
		t.Run(tc.name, func(t *testing.T) {
			d, backend, claim := newWriteRun(t, tc.name)

			var seen string

			model := writeModel(t, &seen)

			if _, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 1, modelFor(model)); err != nil {
				t.Fatal(err)
			}

			if _, err := d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1); err != nil {
				t.Fatal(err)
			}

			approvals, _ := d.runs.ListApprovals(t.Context(), d.u, d.run.ID)
			if tc.name == "deny" {
				if _, err := d.runs.DecideApproval(t.Context(), d.u, d.run.ID, approvals[0].ID, false,
					approvals[0].ArgumentDigest); err != nil {
					t.Fatal(err)
				}
			} else if _, err := d.pool.Exec(t.Context(),
				`UPDATE agent_approvals SET expires_at = clock_timestamp() - interval '1 second' WHERE run_id = $1`,
				d.run.ID); err != nil {
				t.Fatal(err)
			}

			if out, err := d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1); err != nil ||
				!out.AwaitApproval.IsZero() {
				t.Fatalf("dispatch=%+v err=%v", out, err)
			}

			if _, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 2, modelFor(model)); err != nil {
				t.Fatal(err)
			}

			var got struct {
				Approval string `json:"approval"`
			}

			if backend.calls != 0 || json.Unmarshal([]byte(seen), &got) != nil || got.Approval != tc.want {
				t.Fatalf("backend calls=%d model saw %q", backend.calls, seen)
			}
		})
	}
}

func TestApprovedWriteLostResultIsResentUnderSameKey(t *testing.T) {
	d, backend, claim := newWriteRun(t, "write-crash")

	var seen string

	model := writeModel(t, &seen)

	if _, err := d.runs.StepDurable(t.Context(), d.run.ID, claim.Epoch, 1, modelFor(model)); err != nil {
		t.Fatal(err)
	}

	if _, err := d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1); err != nil {
		t.Fatal(err)
	}

	approvals, _ := d.runs.ListApprovals(t.Context(), d.u, d.run.ID)
	if _, err := d.runs.DecideApproval(t.Context(), d.u, d.run.ID, approvals[0].ID, true,
		approvals[0].ArgumentDigest); err != nil {
		t.Fatal(err)
	}

	if _, err := d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1); err != nil {
		t.Fatal(err)
	}

	// The remote write succeeded but the local result commit was lost.
	if _, err := d.pool.Exec(t.Context(),
		`UPDATE agent_tool_executions SET state = 'reserved', result = NULL WHERE run_id = $1`, d.run.ID); err != nil {
		t.Fatal(err)
	}

	if out, err := d.runs.DispatchDurable(t.Context(), d.run.ID, claim.Epoch, 1); err != nil || out.Terminal {
		t.Fatalf("resend dispatch=%+v err=%v", out, err)
	}

	if backend.calls != 2 || backend.effects() != 1 {
		t.Fatalf("calls=%d effects=%d: idempotency key must deduplicate the resend", backend.calls, backend.effects())
	}

	approvals, _ = d.runs.ListApprovals(t.Context(), d.u, d.run.ID)
	if approvals[0].State != "consumed" {
		t.Fatalf("approval state=%s", approvals[0].State)
	}
}

func TestWriteToolUnavailableWithoutApprovalPath(t *testing.T) {
	d, backend, _ := newWriteRun(t, "request-owned")

	// The request-owned path has no approval grant: a write call fails closed before the backend.
	f := d.fixture
	w := f.newChat(t, d.u)

	run, _, err := f.runs.Start(t.Context(), d.u, w.ChatID, "plain", agent.WriteConfig, startRequest(t, "x"))
	if err != nil {
		t.Fatal(err)
	}

	model := &scriptedModel{testing: t, steps: []func(ai.InvocationRequest) ai.InvocationResult{
		result(ai.StopToolCalls, "", toolCall("w1", "mock.v1.write", `{"title":"x"}`)),
	}}

	got, err := f.runs.Execute(t.Context(), d.u, run.ID, "plain", startRequest(t, "x"), model)
	if err != nil || got.Status != "failed" || backend.calls != 0 {
		t.Fatalf("run=%+v calls=%d err=%v", got, backend.calls, err)
	}
}
