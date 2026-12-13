package agent

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/ai/mockllm"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// durableRun starts and prepares a durable run. Configurations that Start does not admit (the
// GitHub connector) are bound by rewriting the persisted configuration and start fingerprint, as
// an operator-provisioned run would carry them.
func (f boundaryFixture) durableRun(t *testing.T, config, task string) (user.User, Run) {
	t.Helper()

	u, err := f.users.Provision(t.Context(), "durable_"+uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}

	w, err := f.chat.Start(t.Context(), u, "prompt", "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id=$1`,
		w.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	request, _ := json.Marshal(map[string]string{"task": task})
	key := "durable-" + uuid.NewString()

	run, _, err := f.runs.Start(t.Context(), u, w.ChatID, key, "mock-v1", request)
	if err != nil {
		t.Fatal(err)
	}

	if config != "mock-v1" {
		fingerprint := startFingerprint(w.ChatID, config, request)
		if _, err := f.pool.Exec(
			t.Context(),
			`UPDATE agent_runs SET config_version=$2 WHERE id=$1`,
			run.ID,
			config,
		); err != nil {
			t.Fatal(err)
		}

		if _, err := f.pool.Exec(t.Context(),
			`UPDATE agent_start_requests SET fingerprint=$3 WHERE user_id=$1 AND request_key=$2`,
			u.ID, key, fingerprint[:]); err != nil {
			t.Fatal(err)
		}

		run.ConfigVersion = config
	}

	if _, err := f.runs.PrepareDurable(t.Context(), u, run.ID, key, request); err != nil {
		t.Fatalf("PrepareDurable: %v", err)
	}

	return u, run
}

func (f boundaryFixture) runStatus(t *testing.T, u user.User, runID uuid.UUID) Run {
	t.Helper()

	run, err := f.runs.Get(t.Context(), u, runID)
	if err != nil {
		t.Fatal(err)
	}

	return run
}

func staticModel(m ai.InvocationModel) func([]byte) (ai.InvocationModel, error) {
	return func([]byte) (ai.InvocationModel, error) { return m, nil }
}

// githubScript answers like a model using the GitHub connector: it reads issue 82, then
// answers from the tool result it was sent back.
func githubScript(requests *atomic.Int32, sawResult *atomic.Bool) func(mockllm.ScriptRequest) mockllm.Reply {
	return func(r mockllm.ScriptRequest) mockllm.Reply {
		requests.Add(1)

		for _, m := range r.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, "fixture issue body") {
				sawResult.Store(true)

				return mockllm.Reply{Text: "Issue 82 tracks the agent harness.", InputTokens: 60, OutputTokens: 8}
			}
		}

		return mockllm.Reply{
			ToolCalls: []mockllm.ScriptToolCall{
				{ID: "call_issue", Name: "issue_read", Arguments: `{"issue_number":82}`},
			},
			InputTokens:  40,
			OutputTokens: 6,
		}
	}
}

// The real OpenAI adapter, speaking the OpenAI wire protocol to the mock server, drives the
// GitHub MCP connector inside durable steps. A replayed step makes no second provider request
// and a replayed dispatch launches no second tool execution.
func TestDurableLiveModelDrivesGitHubConnector(t *testing.T) {
	f := newBoundaryFixture(t)
	f.runs.connector = fixtureCommand(t, "good")

	var (
		requests  atomic.Int32
		sawResult atomic.Bool
	)

	server := httptest.NewServer(mockllm.New(mockllm.Config{Script: githubScript(&requests, &sawResult)}))
	t.Cleanup(server.Close)

	model := openai.NewModel(server.Client(), "test-key", server.URL+"/v1", "gpt-mock")
	u, run := f.durableRun(t, githubConfig, "Summarize issue 82.")

	claim, err := f.runs.ClaimDurable(t.Context(), run.ID, "wf-live")
	if err != nil {
		t.Fatal(err)
	}

	first, err := f.runs.StepDurable(t.Context(), run.ID, claim.Epoch, 1, staticModel(model))
	if err != nil || first.Terminal || first.Calls != 1 {
		t.Fatalf("step 1=%+v err=%v status=%s", first, err, f.runStatus(t, u, run.ID).TerminalResult)
	}

	if again, err := f.runs.StepDurable(t.Context(), run.ID, claim.Epoch, 1, staticModel(model)); err != nil ||
		again != first || requests.Load() != 1 {
		t.Fatalf("replay=%+v requests=%d err=%v", again, requests.Load(), err)
	}

	for range 2 {
		if out, err := f.runs.DispatchDurable(t.Context(), run.ID, claim.Epoch, 1); err != nil || out.Terminal {
			t.Fatalf("dispatch=%+v err=%v", out, err)
		}
	}

	final, err := f.runs.StepDurable(t.Context(), run.ID, claim.Epoch, 2, staticModel(model))
	if err != nil || !final.Terminal {
		t.Fatalf("final=%+v err=%v", final, err)
	}

	got := f.runStatus(t, u, run.ID)
	if got.Status != "succeeded" || requests.Load() != 2 || !sawResult.Load() {
		t.Fatalf("status=%s result=%s requests=%d sawResult=%v", got.Status, got.TerminalResult, requests.Load(),
			sawResult.Load())
	}

	var executions int
	if err := f.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM agent_tool_executions WHERE run_id=$1 AND tool_name='issue_read' AND state='completed'`,
		run.ID).Scan(&executions); err != nil || executions != 1 {
		t.Fatalf("issue_read executions=%d err=%v", executions, err)
	}

	var usage string
	if err := f.pool.QueryRow(t.Context(),
		`SELECT string_agg(usage_certainty, ',' ORDER BY created_at) FROM agent_attempts WHERE run_id=$1`,
		run.ID).Scan(&usage); err != nil || usage != "final,final" {
		t.Fatalf("usage certainty=%q err=%v", usage, err)
	}
}

type continuationScript struct {
	ai.InvocationModel

	route ai.ContinuationRoute
}

func (m continuationScript) ContinuationRoute() ai.ContinuationRoute { return m.route }

// Opaque continuation produced by step 1 is stored in PostgreSQL with its attempt and reloaded,
// digest-checked, by step 2 on a different Service instance (another worker).
func TestDurableContinuationResumesFromPostgres(t *testing.T) {
	canary := []byte("CONTINUATION_CANARY_" + uuid.NewString())
	route := ai.ContinuationRoute{Provider: "fixture", Model: "fixture-1", Version: "v1"}

	newModel := func(t *testing.T, seen *[]byte) continuationScript {
		t.Helper()

		return continuationScript{route: route, InvocationModel: codeInvocation(
			func(_ context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
				result := ai.InvocationResult{
					InvocationID: r.InvocationID, AttemptID: r.AttemptID, Usage: ai.Usage{Certainty: ai.UsageFinal},
				}

				if len(r.Messages) == 1 {
					result.Stop = ai.StopToolCalls
					result.ToolCalls = []ai.ToolCall{
						{ID: "c1", Name: mockToolName, Arguments: json.RawMessage(`{"key":"alpha"}`)},
					}
					result.Continuation = &ai.Continuation{Provider: "fixture", Version: "v1", Bytes: canary}

					return result, nil
				}

				if r.Continuation != nil {
					*seen = append([]byte(nil), r.Continuation.Bytes...)
				}

				result.Stop = ai.StopFinal
				result.Content = []ai.ContentBlock{{Text: "resumed"}}

				return result, nil
			},
		)}
	}

	prepare := func(t *testing.T) (boundaryFixture, user.User, Run, int64) {
		t.Helper()

		f := newBoundaryFixture(t)
		u, run := f.durableRun(t, "mock-v1", "continue")

		claim, err := f.runs.ClaimDurable(t.Context(), run.ID, "wf-cont")
		if err != nil {
			t.Fatal(err)
		}

		var ignored []byte
		if _, err := f.runs.StepDurable(
			t.Context(),
			run.ID,
			claim.Epoch,
			1,
			staticModel(newModel(t, &ignored)),
		); err != nil {
			t.Fatal(err)
		}

		if _, err := f.runs.DispatchDurable(t.Context(), run.ID, claim.Epoch, 1); err != nil {
			t.Fatal(err)
		}

		return f, u, run, claim.Epoch
	}

	t.Run("resumes on another worker", func(t *testing.T) {
		f, u, run, epoch := prepare(t)
		other := NewService(f.pool, f.chat)

		var seen []byte
		if out, err := other.StepDurable(t.Context(), run.ID, epoch, 2, staticModel(newModel(t, &seen))); err != nil ||
			!out.Terminal {
			t.Fatalf("step 2=%+v err=%v", out, err)
		}

		if string(seen) != string(canary) || f.runStatus(t, u, run.ID).Status != "succeeded" {
			t.Fatalf("continuation=%q status=%s", seen, f.runStatus(t, u, run.ID).Status)
		}

		if _, err := f.pool.Exec(t.Context(), `DELETE FROM chats WHERE id=$1`, run.ChatID); err != nil {
			t.Fatal(err)
		}

		var rows int
		if err := f.pool.QueryRow(
			t.Context(),
			`SELECT count(*) FROM agent_durable_continuations WHERE run_id=$1`,
			run.ID,
		).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("continuation rows after Chat deletion=%d err=%v", rows, err)
		}
	})

	t.Run("lost state is explicit", func(t *testing.T) {
		f, u, run, epoch := prepare(t)
		if _, err := f.pool.Exec(
			t.Context(),
			`DELETE FROM agent_durable_continuations WHERE run_id=$1`,
			run.ID,
		); err != nil {
			t.Fatal(err)
		}

		var seen []byte
		if out, err := f.runs.StepDurable(t.Context(), run.ID, epoch, 2, staticModel(newModel(t, &seen))); err != nil ||
			!out.Terminal || seen != nil {
			t.Fatalf("step 2=%+v err=%v seen=%q", out, err, seen)
		}

		if got := f.runStatus(t, u, run.ID); got.Status != "incomplete" ||
			!strings.Contains(string(got.TerminalResult), "continuation_lost") {
			t.Fatalf("status=%s result=%s", got.Status, got.TerminalResult)
		}
	})

	t.Run("another route never resumes it", func(t *testing.T) {
		f, u, run, epoch := prepare(t)

		var seen []byte

		model := newModel(t, &seen)
		model.route.Version = "v2"

		if out, err := f.runs.StepDurable(
			t.Context(),
			run.ID,
			epoch,
			2,
			staticModel(model),
		); err != nil ||
			!out.Terminal ||
			seen != nil {
			t.Fatalf("step 2=%+v err=%v", out, err)
		}

		if got := f.runStatus(t, u, run.ID); got.Status != "incomplete" ||
			!strings.Contains(string(got.TerminalResult), "unsupported_continuation") {
			t.Fatalf("status=%s result=%s", got.Status, got.TerminalResult)
		}
	})
}

// A large connector result is offloaded to an Artifact under a stable identity. When the step
// fails after the publication but before its model attempt starts (here: the database refuses
// the attempt row once), the retried step republishes nothing and sends the same reference.
func TestDurableContextOffloadPublishesOnceAcrossRetries(t *testing.T) {
	f := newBoundaryFixture(t)
	f.runs.connector = fixtureCommand(t, "large")
	enableContextArtifacts(t, f)

	u, run := f.durableRun(t, githubConfig, "Summarize issue 82.")

	claim, err := f.runs.ClaimDurable(t.Context(), run.ID, "wf-offload")
	if err != nil {
		t.Fatal(err)
	}

	var references []string

	model := codeInvocation(func(_ context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
		result := ai.InvocationResult{
			InvocationID: r.InvocationID, AttemptID: r.AttemptID, Usage: ai.Usage{Certainty: ai.UsageFinal},
		}

		if len(r.Messages) == 1 {
			result.Stop = ai.StopToolCalls
			result.ToolCalls = []ai.ToolCall{
				{ID: "big", Name: "issue_read", Arguments: json.RawMessage(`{"issue_number":82}`)},
			}

			return result, nil
		}

		references = append(references, string(r.Messages[2].ToolResult.Value))
		result.Stop = ai.StopFinal
		result.Content = []ai.ContentBlock{{Text: "read via reference"}}

		return result, nil
	})

	if _, err := f.runs.StepDurable(t.Context(), run.ID, claim.Epoch, 1, staticModel(model)); err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.DispatchDurable(t.Context(), run.ID, claim.Epoch, 1); err != nil {
		t.Fatal(err)
	}

	// nextval is not rolled back, so exactly the first step-2 attempt insert fails.
	if _, err := f.pool.Exec(t.Context(), `
		CREATE SEQUENCE fail_attempt_once;
		CREATE FUNCTION fail_attempt_once() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.step_number = 2 AND nextval('fail_attempt_once') = 1 THEN
				RAISE EXCEPTION 'injected attempt failure';
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER fail_attempt_once BEFORE INSERT ON agent_durable_attempts
			FOR EACH ROW EXECUTE FUNCTION fail_attempt_once();`); err != nil {
		t.Fatal(err)
	}

	if _, err := f.runs.StepDurable(t.Context(), run.ID, claim.Epoch, 2, staticModel(model)); err == nil ||
		len(references) != 0 {
		t.Fatalf("injected failure err=%v references=%d", err, len(references))
	}

	var published int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM artifacts WHERE run_id=$1 AND status='committed'`, run.ID).
		Scan(&published); err != nil ||
		published != 1 {
		t.Fatalf("published before the failure=%d err=%v", published, err)
	}

	if out, err := f.runs.StepDurable(
		t.Context(),
		run.ID,
		claim.Epoch,
		2,
		staticModel(model),
	); err != nil ||
		!out.Terminal {
		t.Fatalf("retry=%+v err=%v result=%s", out, err, f.runStatus(t, u, run.ID).TerminalResult)
	}

	if got := f.runStatus(t, u, run.ID); got.Status != "succeeded" {
		t.Fatalf("status=%s result=%s", got.Status, got.TerminalResult)
	}

	id := durableContextArtifactID(run.ID, "big").String()
	if len(references) != 1 || !strings.Contains(references[0], `"content_omitted":true`) ||
		!strings.Contains(references[0], id) {
		t.Fatalf("references=%q", references)
	}

	var artifacts int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM artifacts WHERE run_id=$1`, run.ID).
		Scan(&artifacts); err != nil || artifacts != 1 {
		t.Fatalf("artifacts=%d err=%v", artifacts, err)
	}
}
