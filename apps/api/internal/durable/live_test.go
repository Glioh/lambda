package durable_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/ai/mockllm"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// preparedLive prepares a durable run whose request names no scripted scenario, so
// agent.DurableModelFor routes it to the live model.
func (e env) preparedLive(t *testing.T, task string) (user.User, agent.Run) {
	t.Helper()

	u, err := e.users.Provision(t.Context(), "durable_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}

	w, err := e.chats.Start(t.Context(), u, "prompt", "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		w.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	request, _ := json.Marshal(map[string]string{"task": task})
	key := "durable-" + uuid.NewString()

	run, _, err := e.runs.Start(t.Context(), u, w.ChatID, key, "mock-v1", request)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.runs.PrepareDurable(t.Context(), u, run.ID, key, request); err != nil {
		t.Fatal(err)
	}

	return u, run
}

// resumingModel wraps the real OpenAI adapter with an opaque continuation contract, the way a
// stateful provider route would: it emits provider state with each tool-call result and expects
// it back on the next request. Chat Completions itself is stateless, so the wrapper strips the
// state before the wire call.
type resumingModel struct {
	inner   ai.InvocationModel
	state   []byte
	resumed atomic.Bool
}

func (*resumingModel) ContinuationRoute() ai.ContinuationRoute {
	return ai.ContinuationRoute{Provider: "openai-mock", Model: "gpt-mock", Version: "v1"}
}

func (m *resumingModel) Invoke(ctx context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
	if r.Continuation != nil {
		m.resumed.Store(string(r.Continuation.Bytes) == string(m.state))
		r.Continuation = nil
	}

	result, err := m.inner.Invoke(ctx, r)
	if err == nil && result.Stop == ai.StopToolCalls {
		result.Continuation = &ai.Continuation{Provider: "openai-mock", Version: "v1", Bytes: m.state}
	}

	return result, err
}

// A durable run on real Temporal drives the real OpenAI adapter against the mock server over
// the OpenAI wire protocol: tool call, dispatch, final answer. Model output and opaque
// continuation state stay in PostgreSQL and never reach workflow history.
func TestLiveModelDurableRunKeepsContentAndContinuationOutOfHistory(t *testing.T) {
	e := newEnv(t)
	answer := "ANSWER_CANARY_" + uuid.NewString()
	task := "TASK_CANARY_" + uuid.NewString()

	var requests atomic.Int32

	server := httptest.NewServer(mockllm.New(mockllm.Config{Script: func(r mockllm.ScriptRequest) mockllm.Reply {
		requests.Add(1)

		for _, m := range r.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "mock alpha") {
				return mockllm.Reply{Text: answer, InputTokens: 30, OutputTokens: 5}
			}
		}

		return mockllm.Reply{
			ToolCalls:   []mockllm.ScriptToolCall{{ID: "call_1", Name: r.Tools[0], Arguments: `{"key":"alpha"}`}},
			InputTokens: 20, OutputTokens: 4,
		}
	}}))
	t.Cleanup(server.Close)

	model := &resumingModel{
		inner: openai.NewModel(server.Client(), "test-key", server.URL+"/v1", "gpt-mock"),
		state: []byte("CONTINUATION_CANARY_" + uuid.NewString()),
	}

	u, run := e.preparedLive(t, task)
	e.worker(
		t,
		durable.WorkerOptions{},
		nil,
		&durable.AgentActivities{Runs: e.runs, ModelFor: agent.DurableModelFor(model)},
	)

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" {
		t.Fatalf("status=%s", got)
	}

	if requests.Load() != 2 || !model.resumed.Load() {
		t.Fatalf("provider requests=%d resumed=%v", requests.Load(), model.resumed.Load())
	}

	if n := e.count(t, `SELECT count(*) FROM messages WHERE chat_id=$1 AND role='assistant' AND content=$2`,
		run.ChatID, answer); n != 1 {
		t.Fatalf("published answers=%d", n)
	}

	if n := e.count(t, `SELECT count(*) FROM agent_durable_continuations WHERE run_id=$1`, run.ID); n != 1 {
		t.Fatalf("continuation rows=%d", n)
	}

	for _, needle := range []string{
		task, answer, string(model.state), base64.StdEncoding.EncodeToString(model.state), "mock alpha",
	} {
		if e.historyContains(t, run.ID, needle) {
			t.Fatalf("%q reached Temporal history", needle[:min(len(needle), 24)])
		}
	}
}
