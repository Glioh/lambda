package durable_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	enumspb "go.temporal.io/api/enums/v1"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/durable"
)

// AH7.5 recovery on real Temporal and PostgreSQL. Each test injects one fault at a named point and
// asserts the run converges to a recorded outcome without a duplicate model call, effect or
// publication. Outages of Temporal or PostgreSQL themselves are covered by the reconciler tests
// and the runbook; stopping shared containers here would disturb concurrent suites.

// gateModel blocks its first invocation until released, then answers finally.
type gateModel struct {
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func newGateModel() *gateModel {
	return &gateModel{entered: make(chan struct{}), release: make(chan struct{})}
}

func (m *gateModel) Invoke(ctx context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
	if m.calls.Add(1) == 1 {
		close(m.entered)

		select {
		case <-m.release:
		case <-ctx.Done():
			return ai.InvocationResult{
				InvocationID: r.InvocationID, AttemptID: r.AttemptID, Stop: ai.StopCancelled, Cancelled: true,
				Usage: ai.Usage{Certainty: ai.UsageUnknown}, Err: ctx.Err(),
			}, ctx.Err()
		}
	}

	return ai.InvocationResult{
		InvocationID: r.InvocationID, AttemptID: r.AttemptID, Stop: ai.StopFinal,
		Content: []ai.ContentBlock{{Text: "late answer"}}, Usage: ai.Usage{Certainty: ai.UsageFinal},
	}, nil
}

func (e env) workflowStatus(t *testing.T, run agent.Run) enumspb.WorkflowExecutionStatus {
	t.Helper()

	status, found, err := e.client.AgentRunStatus(t.Context(), run.ID)
	if err != nil || !found {
		t.Fatalf("workflow status found=%v err=%v", found, err)
	}

	return status
}

func TestWorkspaceDeletionDuringDurableRunPublishesNothing(t *testing.T) {
	e := newEnv(t)
	u, run := e.prepared(t, "task", "zero")
	model := newGateModel()

	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{
		Runs: e.runs, ModelFor: func([]byte) (ai.InvocationModel, error) { return model, nil },
	})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	<-model.entered

	if err := e.projects.Delete(t.Context(), u.ID, run.ProjectWorkspaceID); err != nil {
		t.Fatal(err)
	}

	close(model.release)
	e.wait(t, run.ID)

	if n := e.count(t, `SELECT count(*) FROM agent_runs WHERE id = $1`, run.ID); n != 0 {
		t.Fatalf("run rows after deletion=%d", n)
	}

	if n := e.count(t, `SELECT count(*) FROM agent_durable_runs WHERE run_id = $1`, run.ID); n != 0 {
		t.Fatalf("durable rows after deletion=%d", n)
	}

	if got := e.workflowStatus(t, run); got != enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED {
		t.Fatalf("workflow status=%v", got)
	}
}

func TestHistoryChangeSupersedesDurableRun(t *testing.T) {
	e := newEnv(t)
	u, run := e.prepared(t, "task", "zero")
	model := newGateModel()

	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{
		Runs: e.runs, ModelFor: func([]byte) (ai.InvocationModel, error) { return model, nil },
	})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	<-model.entered

	if _, err := e.chats.Send(t.Context(), u, run.ChatID, "a newer prompt", "supersede"); err != nil {
		t.Fatal(err)
	}

	close(model.release)
	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "superseded" {
		t.Fatalf("status=%s", got)
	}

	if n := e.count(t, `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, run.ChatID); n != 0 {
		t.Fatalf("stale publication messages=%d", n)
	}
}

// The step commits its result and the worker stops around the acknowledgement. Whichever side of
// the acknowledgement the stop lands on, the retry replays the committed result: one model call,
// one publication.
func TestAcknowledgementLossReplaysCommittedStep(t *testing.T) {
	e := newEnv(t)
	u, run := e.prepared(t, "task", "zero")

	var calls atomic.Int32

	model := modelFunc(func(_ context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
		calls.Add(1)

		return ai.InvocationResult{
			InvocationID: r.InvocationID, AttemptID: r.AttemptID, Stop: ai.StopFinal,
			Content: []ai.ContentBlock{{Text: "answer"}}, Usage: ai.Usage{Certainty: ai.UsageFinal},
		}, nil
	})
	acts := &durable.AgentActivities{
		Runs:     e.runs,
		ModelFor: func([]byte) (ai.InvocationModel, error) { return model, nil },
	}
	stopFirst := e.worker(t, durable.WorkerOptions{StopTimeout: time.Millisecond}, nil, acts)

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if e.count(t, `SELECT count(*) FROM agent_attempts WHERE run_id = $1`, run.ID) > 0 {
			break
		}
	}

	stopFirst()
	e.worker(t, durable.WorkerOptions{}, nil, acts)
	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" || calls.Load() != 1 {
		t.Fatalf("status=%s model calls=%d", got, calls.Load())
	}

	if n := e.count(t, `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, run.ChatID); n != 1 {
		t.Fatalf("assistant messages=%d", n)
	}
}

type modelFunc func(context.Context, ai.InvocationRequest) (ai.InvocationResult, error)

func (f modelFunc) Invoke(ctx context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
	return f(ctx, r)
}
