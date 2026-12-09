package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type scriptedModel struct {
	testing *testing.T
	steps   []func(ai.InvocationRequest) ai.InvocationResult
	before  func(ai.InvocationRequest)
	calls   int
}

func (m *scriptedModel) Invoke(_ context.Context, request ai.InvocationRequest) (ai.InvocationResult, error) {
	m.testing.Helper()

	if m.calls >= len(m.steps) {
		m.testing.Fatalf("unexpected model invocation %d", m.calls+1)
	}

	step := m.steps[m.calls]
	m.calls++
	if m.before != nil {
		m.before(request)
	}

	result := step(request)
	result.InvocationID, result.AttemptID = request.InvocationID, request.AttemptID
	if result.Usage.Certainty == "" {
		result.Usage.Certainty = ai.UsageUnknown
	}

	return result, result.Err
}

type deadlineModel struct{ calls int }

func (m *deadlineModel) Invoke(ctx context.Context, request ai.InvocationRequest) (ai.InvocationResult, error) {
	m.calls++

	<-ctx.Done()

	return ai.InvocationResult{
		InvocationID: request.InvocationID, AttemptID: request.AttemptID,
		Stop: ai.StopCancelled, Usage: ai.Usage{Certainty: ai.UsageUnknown}, Err: ctx.Err(), Cancelled: true,
	}, ctx.Err()
}

type waitForCancelModel struct{ entered chan struct{} }

func (m waitForCancelModel) Invoke(ctx context.Context, request ai.InvocationRequest) (ai.InvocationResult, error) {
	close(m.entered)
	<-ctx.Done()
	result := ai.InvocationResult{
		InvocationID: request.InvocationID, AttemptID: request.AttemptID,
		Stop:      ai.StopCancelled,
		ToolCalls: []ai.ToolCall{toolCall("cancelled-call", "mock.v1.read", `{"key":"alpha"}`)},
		Usage:     ai.Usage{Certainty: ai.UsageUnknown}, Err: ctx.Err(), Cancelled: true,
	}

	return result, ctx.Err()
}

type coordinatedModel struct {
	calls        atomic.Int32
	entered      chan int
	firstRelease chan struct{}
	release      chan struct{}
	steps        []ai.InvocationResult
}

func (m *coordinatedModel) Invoke(ctx context.Context, request ai.InvocationRequest) (ai.InvocationResult, error) {
	i := int(m.calls.Add(1)) - 1
	select {
	case m.entered <- i:
	case <-ctx.Done():
		return ai.InvocationResult{}, ctx.Err()
	}

	switch i {
	case 0:
		select {
		case <-m.firstRelease:
		case <-ctx.Done():
			return ai.InvocationResult{}, ctx.Err()
		}
	case 1:
		select {
		case <-m.release:
		case <-ctx.Done():
			return ai.InvocationResult{}, ctx.Err()
		}
	}

	result := m.steps[i]
	result.InvocationID, result.AttemptID = request.InvocationID, request.AttemptID
	result.Usage.Certainty = ai.UsageUnknown

	return result, nil
}

func result(stop ai.StopReason, content string, calls ...ai.ToolCall) func(ai.InvocationRequest) ai.InvocationResult {
	return func(ai.InvocationRequest) ai.InvocationResult {
		return ai.InvocationResult{
			Stop: stop, Content: []ai.ContentBlock{{Text: content}}, ToolCalls: calls,
			Usage: ai.Usage{Certainty: ai.UsageUnknown},
		}
	}
}

func toolCall(id, name, args string) ai.ToolCall {
	return ai.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(args)}
}

func startRequest(t *testing.T, prompt string) []byte {
	t.Helper()

	request, err := json.Marshal(map[string]string{"task": prompt})
	if err != nil {
		t.Fatal(err)
	}

	return request
}

func startRun(t *testing.T, f fixture, u user.User, wChatID uuid.UUID, key, prompt string) agent.Run {
	t.Helper()

	run, replay, err := f.runs.Start(t.Context(), u, wChatID, key, "mock-v1", startRequest(t, prompt))
	if err != nil || replay {
		t.Fatalf("Start: replay=%v err=%v", replay, err)
	}

	return run
}

func execute(
	t *testing.T,
	f fixture,
	u user.User,
	run agent.Run,
	key, prompt string,
	model ai.InvocationModel,
) (agent.Run, error) {
	t.Helper()
	return f.runs.Execute(t.Context(), u, run.ID, key, startRequest(t, prompt), model)
}

func TestExecuteZeroAndOneCall(t *testing.T) {
	t.Run("zero", func(t *testing.T) {
		f := newFixture(t)
		u := f.newUser(t)
		w := f.newChat(t, u)
		run := startRun(t, f, u, w.ChatID, "execute-zero", "do nothing")
		model := &scriptedModel{
			testing: t,
			steps:   []func(ai.InvocationRequest) ai.InvocationResult{result(ai.StopFinal, "done")},
		}

		got, err := execute(t, f, u, run, "execute-zero", "do nothing", model)
		if err != nil || got.Status != "succeeded" || model.calls != 1 {
			t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
		}
	})

	t.Run("one tool", func(t *testing.T) {
		f := newFixture(t)
		u := f.newUser(t)
		w := f.newChat(t, u)
		run := startRun(t, f, u, w.ChatID, "execute-one", "read alpha")
		model := &scriptedModel{testing: t, steps: []func(ai.InvocationRequest) ai.InvocationResult{
			result(ai.StopToolCalls, "", toolCall("call-1", "mock.v1.read", `{"key":"alpha"}`)),
			func(request ai.InvocationRequest) ai.InvocationResult {
				if len(request.Messages) != 3 || request.Messages[2].ToolResult == nil ||
					request.Messages[2].ToolResult.CallID != "call-1" {
					t.Fatalf("tool result did not pair to call: %+v", request.Messages)
				}

				var value struct {
					UserID uuid.UUID `json:"user_id"`
					ChatID uuid.UUID `json:"chat_id"`
					RunID  uuid.UUID `json:"run_id"`
					Value  string    `json:"value"`
				}
				if err := json.Unmarshal(
					request.Messages[2].ToolResult.Value,
					&value,
				); err != nil || value.UserID != u.ID || value.ChatID != w.ChatID || value.RunID != run.ID ||
					value.Value != "mock alpha" {
					t.Fatalf("scope/value=%+v err=%v", value, err)
				}

				return ai.InvocationResult{
					Stop:    ai.StopFinal,
					Content: []ai.ContentBlock{{Text: "read"}},
					Usage:   ai.Usage{Certainty: ai.UsageUnknown},
				}
			},
		}}

		got, err := execute(t, f, u, run, "execute-one", "read alpha", model)
		if err != nil || got.Status != "succeeded" || model.calls != 2 {
			t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
		}
	})
}

func TestExecuteBatchAndInvalidCalls(t *testing.T) {
	t.Run("multiple calls", func(t *testing.T) {
		f := newFixture(t)
		u := f.newUser(t)
		w := f.newChat(t, u)
		run := startRun(t, f, u, w.ChatID, "execute-batch", "read both")

		model := &scriptedModel{testing: t, steps: []func(ai.InvocationRequest) ai.InvocationResult{
			result(
				ai.StopToolCalls,
				"",
				toolCall("call-a", "mock.v1.read", `{"key":"alpha"}`),
				toolCall("call-b", "mock.v1.read", `{"key":"beta"}`),
			),
			result(ai.StopFinal, "both"),
		}}
		got, err := execute(t, f, u, run, "execute-batch", "read both", model)
		if err != nil || got.Status != "succeeded" || model.calls != 2 {
			t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
		}
	})

	for _, tc := range []struct {
		name string
		call ai.ToolCall
	}{
		{"unknown tool", toolCall("id", "other", `{"key":"alpha"}`)},
		{"malformed args", toolCall("id", "mock.v1.read", `{"key":`)},
		{"extra field", toolCall("id", "mock.v1.read", `{"key":"alpha","user_id":"other"}`)},
		{"wrong type", toolCall("id", "mock.v1.read", `{"key":2}`)},
		{"missing field", toolCall("id", "mock.v1.read", `{}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			u := f.newUser(t)
			w := f.newChat(t, u)
			key := "execute-invalid-" + strings.ReplaceAll(tc.name, " ", "-")
			run := startRun(t, f, u, w.ChatID, key, "invalid")

			model := &scriptedModel{
				testing: t,
				steps:   []func(ai.InvocationRequest) ai.InvocationResult{result(ai.StopToolCalls, "", tc.call)},
			}
			got, err := execute(t, f, u, run, key, "invalid", model)
			if err != nil || got.Status != "failed" {
				t.Fatalf("run=%+v err=%v", got, err)
			}
		})
	}
}

func TestDispatchToolRequiresExactCommittedCall(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	run := startRun(t, f, u, w.ChatID, "dispatch-boundary-membership", "read")
	invocationID, attemptID := uuid.New(), uuid.New()
	call := toolCall("provider-call", "mock.v1.read", `{"key":"alpha"}`)

	request := ai.InvocationRequest{
		InvocationID: invocationID.String(), AttemptID: attemptID.String(),
		Messages: []ai.InvocationMessage{{Role: ai.RoleUser, Content: "read"}},
	}
	result := ai.InvocationResult{
		InvocationID: invocationID.String(), AttemptID: attemptID.String(),
		Stop: ai.StopToolCalls, Usage: ai.Usage{Certainty: ai.UsageFinal}, ToolCalls: []ai.ToolCall{call},
	}
	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		1,
		request,
		result,
		nil,
	); err != nil {
		t.Fatal(err)
	}

	got, err := f.runs.DispatchTool(t.Context(), u, run.ID, invocationID, attemptID, call)
	if err != nil || got.Resource.Value != "mock alpha" || got.ExecutionID == "" || got.ArgumentDigest == "" {
		t.Fatalf("dispatch=%+v err=%v", got, err)
	}

	replay, err := f.runs.DispatchTool(t.Context(), u, run.ID, invocationID, attemptID, call)
	if err != nil || replay.ExecutionID != got.ExecutionID || replay.ArgumentDigest != got.ArgumentDigest {
		t.Fatalf("replay=%+v initial=%+v err=%v", replay, got, err)
	}

	whitespaceReplay, err := f.runs.DispatchTool(
		t.Context(), u, run.ID, invocationID, attemptID,
		toolCall(call.ID, call.Name, `{ "key" : "alpha" }`),
	)
	if err != nil || whitespaceReplay.ArgumentDigest != got.ArgumentDigest {
		t.Fatalf("canonical replay=%+v initial=%+v err=%v", whitespaceReplay, got, err)
	}

	for _, changed := range []ai.ToolCall{
		toolCall("fabricated", call.Name, `{"key":"alpha"}`),
		toolCall(call.ID, call.Name, `{"key":"beta"}`),
	} {
		if _, err := f.runs.DispatchTool(
			t.Context(),
			u,
			run.ID,
			invocationID,
			attemptID,
			changed,
		); !errors.Is(
			err,
			agent.ErrIdentityMismatch,
		) {
			t.Fatalf("changed call admitted: %+v err=%v", changed, err)
		}
	}

	if _, err := f.runs.DispatchTool(t.Context(), u, run.ID, invocationID, uuid.New(), call); err == nil {
		t.Fatal("fabricated attempt admitted")
	}
}

//nolint:wsl_v5 // The end-to-end scenario keeps admission and replay evidence together.
func TestDispatchToolAdmissionIsAtomicAndBounded(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	run := startRun(t, f, u, w.ChatID, "dispatch-atomic-admission", "read")
	other := agent.NewService(f.pool, f.chats)

	type callIdentity struct {
		invocation, attempt uuid.UUID
		call                ai.ToolCall
	}
	identities := make([]callIdentity, 0, 5)
	invocationID, attemptID := uuid.New(), uuid.New()
	toolCalls := make([]ai.ToolCall, 0, 4)
	for i := range 4 {
		call := toolCall("provider-call-"+string(rune('a'+i)), "mock.v1.read", `{"key":"alpha"}`)
		toolCalls = append(toolCalls, call)
		identities = append(identities, callIdentity{invocationID, attemptID, call})
	}
	request := ai.InvocationRequest{
		InvocationID: invocationID.String(), AttemptID: attemptID.String(),
		Messages: []ai.InvocationMessage{{Role: ai.RoleUser, Content: "read"}},
	}
	completed := ai.InvocationResult{
		InvocationID: invocationID.String(), AttemptID: attemptID.String(),
		Stop: ai.StopToolCalls, Usage: ai.Usage{Certainty: ai.UsageFinal}, ToolCalls: toolCalls,
	}
	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		1,
		request,
		completed,
		nil,
	); err != nil {
		t.Fatal(err)
	}
	invocationID, attemptID = uuid.New(), uuid.New()
	lastCall := toolCall("provider-call-e", "mock.v1.read", `{"key":"alpha"}`)
	request = ai.InvocationRequest{
		InvocationID: invocationID.String(), AttemptID: attemptID.String(),
		Messages: []ai.InvocationMessage{{Role: ai.RoleUser, Content: "read"}},
	}
	completed = ai.InvocationResult{
		InvocationID: invocationID.String(), AttemptID: attemptID.String(),
		Stop: ai.StopToolCalls, Usage: ai.Usage{Certainty: ai.UsageFinal}, ToolCalls: []ai.ToolCall{lastCall},
	}
	if _, err := f.runs.RecordAttempt(
		t.Context(),
		u,
		run.ID,
		invocationID,
		attemptID,
		2,
		request,
		completed,
		nil,
	); err != nil {
		t.Fatal(err)
	}
	identities = append(identities, callIdentity{invocationID, attemptID, lastCall})
	first := identities[0]
	type outcome struct {
		result agent.ToolResult
		err    error
	}
	start := make(chan struct{})
	results := make(chan outcome, 2)
	for _, service := range []*agent.Service{f.runs, other} {
		go func(service *agent.Service) {
			<-start
			got, err := service.DispatchTool(t.Context(), u, run.ID, first.invocation, first.attempt, first.call)
			results <- outcome{got, err}
		}(service)
	}
	close(start)
	a, b := <-results, <-results
	if (a.err != nil && !errors.Is(a.err, agent.ErrToolInProgress)) ||
		(b.err != nil && !errors.Is(b.err, agent.ErrToolInProgress)) ||
		(a.err != nil && b.err != nil) ||
		(a.err == nil && b.err == nil && a.result.ExecutionID != b.result.ExecutionID) {
		t.Fatalf("concurrent dispatch results: a=%+v b=%+v", a, b)
	}
	var admitted int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_tool_executions WHERE run_id=$1`, run.ID).
		Scan(&admitted); err != nil ||
		admitted != 1 {
		t.Fatalf("admitted=%d err=%v; want one reservation", admitted, err)
	}

	for _, identity := range identities[1:4] {
		if _, err := f.runs.DispatchTool(
			t.Context(),
			u,
			run.ID,
			identity.invocation,
			identity.attempt,
			identity.call,
		); err != nil {
			t.Fatalf("admit within cap: %v", err)
		}
	}
	var replays int
	for _, identity := range identities[:4] {
		if _, err := other.DispatchTool(
			t.Context(),
			u,
			run.ID,
			identity.invocation,
			identity.attempt,
			identity.call,
		); err != nil {
			t.Fatalf("replay at cap: %v", err)
		}
		replays++
	}
	if replays != 4 {
		t.Fatalf("replays=%d", replays)
	}
	if _, err := f.runs.DispatchTool(
		t.Context(),
		u,
		run.ID,
		identities[4].invocation,
		identities[4].attempt,
		identities[4].call,
	); !errors.Is(
		err,
		agent.ErrToolBudgetExceeded,
	) {
		t.Fatalf("fifth execution error=%v", err)
	}
}

//nolint:wsl_v5 // Keep the three lifecycle denial variants in one integration scenario.
func TestDispatchToolDeniesInactiveRunBeforeAdmission(t *testing.T) {
	for _, mode := range []string{"cancelled", "superseded", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			u := f.newUser(t)
			w := f.newChat(t, u)
			key := "dispatch-inactive-" + mode
			run := startRun(t, f, u, w.ChatID, key, "read")
			invocationID, attemptID := uuid.New(), uuid.New()
			call := toolCall("provider-call", "mock.v1.read", `{"key":"alpha"}`)
			request := ai.InvocationRequest{
				InvocationID: invocationID.String(), AttemptID: attemptID.String(),
				Messages: []ai.InvocationMessage{{Role: ai.RoleUser, Content: "read"}},
			}
			result := ai.InvocationResult{
				InvocationID: invocationID.String(), AttemptID: attemptID.String(),
				Stop: ai.StopToolCalls, Usage: ai.Usage{Certainty: ai.UsageFinal}, ToolCalls: []ai.ToolCall{call},
			}
			if _, err := f.runs.RecordAttempt(
				t.Context(),
				u,
				run.ID,
				invocationID,
				attemptID,
				1,
				request,
				result,
				nil,
			); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "cancelled":
				if _, err := f.runs.Cancel(t.Context(), u, run.ID); err != nil {
					t.Fatal(err)
				}
			case "superseded":
				if _, _, err := f.runs.Start(
					t.Context(),
					u,
					w.ChatID,
					key+"-new",
					"mock-v1",
					startRequest(t, "new"),
				); err != nil {
					t.Fatal(err)
				}
			case "deleted":
				if err := f.projects.Delete(t.Context(), u.ID, w.ID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.runs.DispatchTool(t.Context(), u, run.ID, invocationID, attemptID, call); err == nil {
				t.Fatal("inactive run dispatched")
			}
			var admissions int
			if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_tool_executions WHERE run_id=$1`, run.ID).
				Scan(&admissions); err == nil &&
				admissions != 0 {
				t.Fatalf("inactive run has %d admissions", admissions)
			}
		})
	}
}

func TestDispatchAuditDoesNotLogArguments(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	run := startRun(t, f, u, w.ChatID, "dispatch-audit-redaction", "read")

	var logs bytes.Buffer

	ctx := telemetry.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))
	secret := "dispatch-secret-sentinel"

	model := &scriptedModel{testing: t, steps: []func(ai.InvocationRequest) ai.InvocationResult{
		result(ai.StopToolCalls, "", toolCall("provider-call", "mock.v1.read", `{"key":"`+secret+`"}`)),
	}}
	if _, err := f.runs.Execute(
		ctx,
		u,
		run.ID,
		"dispatch-audit-redaction",
		startRequest(t, "read"),
		model,
	); err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(logs.Bytes(), []byte(secret)) || bytes.Contains(logs.Bytes(), []byte(`"key"`)) {
		t.Fatalf("tool arguments leaked into audit log: %s", logs.String())
	}

	if !bytes.Contains(logs.Bytes(), []byte(`"outcome":"denied"`)) {
		t.Fatalf("expected redacted denial event: %s", logs.String())
	}
}

func TestExecuteBudgetsNoProgressAndTerminalStops(t *testing.T) {
	t.Run("input preflight", func(t *testing.T) {
		f := newFixture(t)
		u := f.newUser(t)
		w := f.newChat(t, u)
		prompt := strings.Repeat("x", 9000)
		run := startRun(t, f, u, w.ChatID, "execute-input-cap", prompt)

		model := &scriptedModel{testing: t}
		got, err := execute(t, f, u, run, "execute-input-cap", prompt, model)
		if err != nil || got.Status != "budget_exhausted" || model.calls != 0 {
			t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
		}
	})

	t.Run("output preflight", func(t *testing.T) {
		f := newFixture(t)
		u := f.newUser(t)
		w := f.newChat(t, u)
		run := startRun(t, f, u, w.ChatID, "execute-output-cap", "large result")

		model := &scriptedModel{
			testing: t,
			steps:   []func(ai.InvocationRequest) ai.InvocationResult{result(ai.StopFinal, strings.Repeat("x", 5000))},
		}
		got, err := execute(t, f, u, run, "execute-output-cap", "large result", model)
		if err != nil || got.Status != "budget_exhausted" || model.calls != 1 {
			t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
		}
	})

	t.Run("invocation exhaustion", func(t *testing.T) {
		f := newFixture(t)
		u := f.newUser(t)
		w := f.newChat(t, u)
		run := startRun(t, f, u, w.ChatID, "execute-invocation-cap", "read")

		model := &scriptedModel{testing: t, steps: []func(ai.InvocationRequest) ai.InvocationResult{
			result(ai.StopToolCalls, "", toolCall("first", "mock.v1.read", `{"key":"alpha"}`)),
			result(ai.StopToolCalls, "", toolCall("second", "mock.v1.read", `{"key":"beta"}`)),
		}}
		got, err := execute(t, f, u, run, "execute-invocation-cap", "read", model)
		if err != nil || got.Status != "budget_exhausted" || model.calls != 2 {
			t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
		}
	})

	t.Run("terminal race prevents dispatch", func(t *testing.T) {
		f := newFixture(t)
		u := f.newUser(t)
		w := f.newChat(t, u)
		run := startRun(t, f, u, w.ChatID, "execute-terminal-race", "race")

		model := &scriptedModel{
			testing: t,
			steps: []func(ai.InvocationRequest) ai.InvocationResult{
				result(ai.StopToolCalls, "", toolCall("never", "mock.v1.read", `{"key":"alpha"}`)),
			},
			before: func(ai.InvocationRequest) {
				if _, err := f.runs.Cancel(t.Context(), u, run.ID); err != nil {
					t.Fatal(err)
				}
			},
		}
		got, err := execute(t, f, u, run, "execute-terminal-race", "race", model)
		if err != nil || got.Status != "cancelled" || model.calls != 1 {
			t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
		}

		var attempts int
		if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_attempts WHERE run_id = $1`, run.ID).
			Scan(&attempts); err != nil ||
			attempts != 0 {
			t.Fatalf("persisted attempts=%d err=%v", attempts, err)
		}
	})

	t.Run("attempt persistence failure finalizes the request", func(t *testing.T) {
		f := newFixture(t)
		u := f.newUser(t)
		w := f.newChat(t, u)
		key := "execute-persistence-failure"

		run := startRun(t, f, u, w.ChatID, key, "persist")
		if _, err := f.pool.Exec(
			t.Context(),
			`CREATE FUNCTION fail_agent_attempt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected attempt failure'; END $$;
CREATE TRIGGER fail_agent_attempt BEFORE INSERT ON agent_attempts FOR EACH ROW EXECUTE FUNCTION fail_agent_attempt()`,
		); err != nil {
			t.Fatal(err)
		}

		model := &scriptedModel{
			testing: t,
			steps: []func(ai.InvocationRequest) ai.InvocationResult{
				result(ai.StopToolCalls, "", toolCall("never", "mock.v1.read", `{"key":"alpha"}`)),
			},
		}
		got, err := execute(t, f, u, run, key, "persist", model)
		if err != nil || got.Status != "failed" || model.calls != 1 {
			t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
		}
		// The fixed mock dispatcher is pure; this checks run control/persistence only,
		// not an externally observable tool side effect.

		var attempts int
		if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_attempts WHERE run_id = $1`, run.ID).
			Scan(&attempts); err != nil ||
			attempts != 0 {
			t.Fatalf("persisted attempts=%d err=%v", attempts, err)
		}
	})

	t.Run("supersession during inference prevents dispatch", func(t *testing.T) {
		f := newFixture(t)
		u := f.newUser(t)
		w := f.newChat(t, u)
		run := startRun(t, f, u, w.ChatID, "execute-supersession-race", "stale")

		model := &scriptedModel{
			testing: t,
			steps: []func(ai.InvocationRequest) ai.InvocationResult{
				result(ai.StopToolCalls, "", toolCall("stale", "mock.v1.read", `{"key":"alpha"}`)),
			},
			before: func(ai.InvocationRequest) {
				if _, err := f.pool.Exec(
					t.Context(),
					`UPDATE chats SET pending_agent_generation_id = $1 WHERE id = $2`,
					uuid.New(),
					w.ChatID,
				); err != nil {
					t.Fatal(err)
				}
			},
		}
		got, err := execute(t, f, u, run, "execute-supersession-race", "stale", model)
		if err != nil || got.Status != "superseded" || model.calls != 1 {
			t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
		}

		var attempts int
		if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_attempts WHERE run_id = $1`, run.ID).
			Scan(&attempts); err != nil ||
			attempts != 0 {
			t.Fatalf("persisted attempts=%d err=%v", attempts, err)
		}
	})

	t.Run("no progress", func(t *testing.T) {
		f := newFixture(t)
		u := f.newUser(t)
		w := f.newChat(t, u)
		run := startRun(t, f, u, w.ChatID, "execute-no-progress", "repeat")
		call := toolCall("repeat", "mock.v1.read", `{"key":"alpha"}`)

		model := &scriptedModel{testing: t, steps: []func(ai.InvocationRequest) ai.InvocationResult{
			result(ai.StopToolCalls, "", call), result(ai.StopToolCalls, "", call),
		}}
		got, err := execute(t, f, u, run, "execute-no-progress", "repeat", model)
		if err != nil || got.Status != "incomplete" || model.calls != 2 {
			t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
		}
	})

	for _, stop := range []struct {
		reason ai.StopReason
		status string
	}{{ai.StopRefusal, "failed"}, {ai.StopLength, "incomplete"}} {
		t.Run(string(stop.reason), func(t *testing.T) {
			f := newFixture(t)
			u := f.newUser(t)
			w := f.newChat(t, u)
			key := "execute-stop-" + string(stop.reason)
			run := startRun(t, f, u, w.ChatID, key, "stop")

			model := &scriptedModel{
				testing: t,
				steps:   []func(ai.InvocationRequest) ai.InvocationResult{result(stop.reason, "partial")},
			}
			got, err := execute(t, f, u, run, key, "stop", model)
			if err != nil || got.Status != stop.status {
				t.Fatalf("run=%+v err=%v", got, err)
			}
		})
	}

	t.Run("unowned run does not invoke", func(t *testing.T) {
		f := newFixture(t)
		u, other := f.newUser(t), f.newUser(t)
		w := f.newChat(t, u)

		run := startRun(t, f, u, w.ChatID, "execute-owner", "read")
		model := &scriptedModel{testing: t}
		if _, err := f.runs.Execute(
			t.Context(),
			other,
			run.ID,
			"execute-owner",
			startRequest(t, "read"),
			model,
		); !errors.Is(err, agent.ErrRunNotFound) ||
			model.calls != 0 {
			t.Fatalf("calls=%d err=%v", model.calls, err)
		}
	})
}

func TestExecuteCancellationAndReplay(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	run := startRun(t, f, u, w.ChatID, "execute-cancel", "cancel")
	ctx, cancel := context.WithCancel(t.Context())

	model := &scriptedModel{
		testing: t,
		steps:   []func(ai.InvocationRequest) ai.InvocationResult{result(ai.StopFinal, "should not publish")},
		before:  func(ai.InvocationRequest) { cancel() },
	}
	got, err := f.runs.Execute(ctx, u, run.ID, "execute-cancel", startRequest(t, "cancel"), model)
	if err != nil || got.Status != "cancelled" || model.calls != 1 {
		t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
	}

	replay, err := f.runs.Execute(t.Context(), u, run.ID, "execute-cancel", startRequest(t, "cancel"), model)
	if err != nil || replay.Status != "cancelled" || model.calls != 1 {
		t.Fatalf("replay=%+v calls=%d err=%v", replay, model.calls, err)
	}

	if _, err := f.runs.Execute(
		t.Context(),
		u,
		run.ID,
		"execute-cancel",
		startRequest(t, "different task"),
		model,
	); !errors.Is(err, agent.ErrInvalidRequest) ||
		model.calls != 1 {
		t.Fatalf("mismatched start request invoked model: calls=%d err=%v", model.calls, err)
	}
}

func TestExecuteStartReplayDoesNotInvoke(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	key, prompt := "execute-start-replay", "replay"

	run := startRun(t, f, u, w.ChatID, key, prompt)
	replayed, isReplay, err := f.runs.Start(t.Context(), u, w.ChatID, key, "mock-v1", startRequest(t, prompt))
	if err != nil || !isReplay || replayed.ID != run.ID {
		t.Fatalf("replay=%v run=%+v err=%v", isReplay, replayed, err)
	}

	model := &scriptedModel{testing: t}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got, err := f.runs.Execute(ctx, u, replayed.ID, key, startRequest(t, prompt), model)
	if err != nil || got.Status != "running" || model.calls != 0 {
		t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
	}
}

func TestExecuteMalformedStartedTaskIsTerminal(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	request := []byte(`{"task":3}`)

	run, replay, err := f.runs.Start(t.Context(), u, w.ChatID, "execute-invalid-task", "mock-v1", request)
	if err != nil || replay {
		t.Fatalf("Start replay=%v err=%v", replay, err)
	}

	model := &scriptedModel{testing: t}
	got, err := f.runs.Execute(t.Context(), u, run.ID, "execute-invalid-task", request, model)
	if err != nil || got.Status != "failed" || model.calls != 0 {
		t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
	}
}

func TestExecuteDeletedRunDoesNotReachInference(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	key, prompt := "execute-deleted-run", "not executable"

	run := startRun(t, f, u, w.ChatID, key, prompt)
	if err := f.projects.Delete(t.Context(), u.ID, w.ID); err != nil {
		t.Fatal(err)
	}

	model := &scriptedModel{testing: t}
	if _, err := f.runs.Execute(
		t.Context(),
		u,
		run.ID,
		key,
		startRequest(t, prompt),
		model,
	); !errors.Is(err, agent.ErrRunNotFound) ||
		model.calls != 0 {
		t.Fatalf("model calls=%d err=%v", model.calls, err)
	}
}

func TestExecuteCleanupWithClosedDatabaseReturns(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	key, prompt := "execute-cleanup-db-error", "cancel"
	run := startRun(t, f, u, w.ChatID, key, prompt)
	ctx, cancel := context.WithCancel(t.Context())
	model := &scriptedModel{
		testing: t,
		steps:   []func(ai.InvocationRequest) ai.InvocationResult{result(ai.StopFinal, "unused")},
		before: func(ai.InvocationRequest) {
			cancel()
			f.pool.Close()
		},
	}

	started := time.Now()
	_, err := f.runs.Execute(ctx, u, run.ID, key, startRequest(t, prompt), model)
	if err == nil || time.Since(started) > time.Second {
		t.Fatalf("cleanup err=%v elapsed=%s", err, time.Since(started))
	}
}

func TestExecuteClaimAcrossServicesAndAfterFirstAttempt(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	key, prompt := "execute-durable-claim", "read then answer"
	run := startRun(t, f, u, w.ChatID, key, prompt)
	other := agent.NewService(f.pool, f.chats)
	model := &coordinatedModel{
		entered: make(chan int, 2), firstRelease: make(chan struct{}), release: make(chan struct{}),
		steps: []ai.InvocationResult{
			{Stop: ai.StopToolCalls, ToolCalls: []ai.ToolCall{toolCall("first", "mock.v1.read", `{"key":"alpha"}`)}},
			{Stop: ai.StopFinal, Content: []ai.ContentBlock{{Text: "done"}}},
		},
	}

	type outcome struct {
		run agent.Run
		err error
	}

	done := make(chan outcome, 1)

	go func() {
		got, err := f.runs.Execute(t.Context(), u, run.ID, key, startRequest(t, prompt), model)
		done <- outcome{got, err}
	}()

	var releaseOnce, firstReleaseOnce sync.Once

	ownerFinished := false

	t.Cleanup(func() {
		firstReleaseOnce.Do(func() { close(model.firstRelease) })
		releaseOnce.Do(func() { close(model.release) })

		if ownerFinished {
			return
		}

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("execution goroutine did not stop")
		}
	})

	select {
	case step := <-model.entered:
		if step != 0 {
			t.Fatalf("first model call step=%d", step)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first model call did not start")
	}

	duplicate, err := other.Execute(t.Context(), u, run.ID, key, startRequest(t, prompt), model)
	if err != nil || duplicate.Status != "running" || model.calls.Load() != 1 {
		t.Fatalf("duplicate=%+v calls=%d err=%v", duplicate, model.calls.Load(), err)
	}

	firstReleaseOnce.Do(func() { close(model.firstRelease) })

	select {
	case step := <-model.entered:
		if step != 1 {
			t.Fatalf("second model call step=%d", step)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second model call did not start after attempt persistence")
	}

	duplicate, err = other.Execute(t.Context(), u, run.ID, key, startRequest(t, prompt), model)
	if err != nil || duplicate.Status != "running" || model.calls.Load() != 2 {
		t.Fatalf("after-attempt duplicate=%+v calls=%d err=%v", duplicate, model.calls.Load(), err)
	}

	releaseOnce.Do(func() { close(model.release) })

	select {
	case result := <-done:
		ownerFinished = true

		if result.err != nil || result.run.Status != "succeeded" {
			t.Fatalf("owner=%+v err=%v", result.run, result.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("execution owner did not finish")
	}

	if model.calls.Load() != 2 {
		t.Fatalf("model calls=%d, want two", model.calls.Load())
	}

	duplicate, err = other.Execute(t.Context(), u, run.ID, key, startRequest(t, prompt), model)
	if err != nil || duplicate.Status != "succeeded" || model.calls.Load() != 2 {
		t.Fatalf("post-attempt duplicate=%+v calls=%d err=%v", duplicate, model.calls.Load(), err)
	}
}

func TestCancelStopsOwnedModelBeforeDispatch(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	key, prompt := "execute-cancel-in-flight", "cancel in flight"
	run := startRun(t, f, u, w.ChatID, key, prompt)
	model := waitForCancelModel{entered: make(chan struct{})}

	type execution struct {
		run agent.Run
		err error
	}

	done := make(chan execution, 1)

	go func() {
		result, err := f.runs.Execute(t.Context(), u, run.ID, key, startRequest(t, prompt), model)
		done <- execution{run: result, err: err}
	}()

	select {
	case <-model.entered:
	case <-time.After(time.Second):
		t.Fatal("model invocation did not start")
	}

	if _, err := f.runs.Cancel(t.Context(), u, run.ID); err != nil {
		t.Fatal(err)
	}

	result := <-done
	if result.err != nil || result.run.Status != "cancelled" {
		t.Fatalf("run=%+v err=%v", result.run, result.err)
	}

	var messages int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM messages WHERE chat_id = $1`, w.ChatID).
		Scan(&messages); err != nil ||
		messages != 1 {
		t.Fatalf("messages=%d err=%v; cancelled invocation was published", messages, err)
	}
}

func TestExecuteDeadlineIsPersisted(t *testing.T) {
	f := newFixture(t)
	u := f.newUser(t)
	w := f.newChat(t, u)
	key := "execute-deadline"
	run := startRun(t, f, u, w.ChatID, key, "wait")

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	model := &deadlineModel{}
	got, err := f.runs.Execute(ctx, u, run.ID, key, startRequest(t, "wait"), model)
	if err != nil || got.Status != "failed" || model.calls != 1 {
		t.Fatalf("run=%+v calls=%d err=%v", got, model.calls, err)
	}

	var result struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(got.TerminalResult, &result); err != nil || result.Reason != "deadline" {
		t.Fatalf("terminal=%s reason=%q err=%v", got.TerminalResult, result.Reason, err)
	}
}
