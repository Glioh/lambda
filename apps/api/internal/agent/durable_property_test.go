package agent_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"pgregory.net/rapid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
)

// countingScripted wraps the public scripted model and counts invocations per logical invocation.
type countingScripted struct {
	mu    sync.Mutex
	calls map[string]int
	inner agent.ScriptedModel
}

func (m *countingScripted) Invoke(ctx context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
	m.mu.Lock()
	m.calls[r.InvocationID]++
	m.mu.Unlock()

	return m.inner.Invoke(ctx, r)
}

// TestDurableTransitionModel explores random interleavings of steps, dispatches, worker crashes
// (a started attempt without a result), lost tool results, workflow re-claims (new epochs) and
// cancellation. Whatever happens, the run publishes at most once, a terminal state never
// changes, no step invokes the model more than twice and every error is a classified refusal.
func TestDurableTransitionModel(t *testing.T) {
	f := newFixture(t)

	rapid.Check(t, func(rt *rapid.T) {
		u := f.newUser(t)
		w := f.newChat(t, u)
		key := "prop-" + uuid.NewString()
		request := []byte(`{"task":"t","scenario":"batch"}`)

		run, _, err := f.runs.Start(t.Context(), u, w.ChatID, key, "mock-v1", request)
		if err != nil {
			rt.Fatal(err)
		}

		if _, err := f.runs.PrepareDurable(t.Context(), u, run.ID, key, request); err != nil {
			rt.Fatal(err)
		}

		claim, err := f.runs.ClaimDurable(t.Context(), run.ID, "wf")
		if err != nil {
			rt.Fatal(err)
		}

		model := &countingScripted{calls: map[string]int{}, inner: agent.ScriptedModel{Scenario: "batch"}}
		modelFor := func([]byte) (ai.InvocationModel, error) { return model, nil }
		step, pendingDispatch, terminal := int16(1), false, ""

		allowed := func(err error) bool {
			return err == nil || errors.Is(err, agent.ErrRunTerminal) || errors.Is(err, agent.ErrSuperseded) ||
				errors.Is(err, agent.ErrDurableEpoch)
		}

		rt.Repeat(map[string]func(*rapid.T){
			"advance": func(rt *rapid.T) {
				var (
					out agent.DurableStep
					err error
				)

				if pendingDispatch {
					out, err = f.runs.DispatchDurable(t.Context(), run.ID, claim.Epoch, step)
					if err == nil && !out.Terminal {
						pendingDispatch = false
						step++
					}
				} else {
					out, err = f.runs.StepDurable(t.Context(), run.ID, claim.Epoch, step, modelFor)
					if err == nil && !out.Terminal && out.Calls > 0 {
						pendingDispatch = true
					}
				}

				if !allowed(err) {
					rt.Fatalf("unclassified error: %v", err)
				}
			},
			"crash_before_record": func(rt *rapid.T) {
				if pendingDispatch {
					rt.Skip("step already recorded")
				}

				_, _ = f.pool.Exec(t.Context(), `INSERT INTO agent_durable_attempts (run_id, attempt_id, step_number,
					epoch, state) VALUES ($1, $2, $3, $4, 'started')`, run.ID, uuid.New(), step, claim.Epoch)
			},
			// A result commit can only be lost while its dispatch is unacknowledged; once the workflow
			// moved to the next step, committed results never disappear.
			"lose_tool_result": func(rt *rapid.T) {
				if !pendingDispatch {
					rt.Skip("no dispatch in flight")
				}

				_, _ = f.pool.Exec(t.Context(), `UPDATE agent_tool_executions SET state = 'reserved', result = NULL
					WHERE run_id = $1 AND state = 'completed'`, run.ID)
			},
			"reclaim_workflow": func(rt *rapid.T) {
				next, err := f.runs.ClaimDurable(t.Context(), run.ID, "wf-"+uuid.NewString()[:8])
				if err == nil {
					claim = next
				} else if !allowed(err) {
					rt.Fatalf("claim error: %v", err)
				}
			},
			"cancel": func(*rapid.T) {
				_, _ = f.runs.RequestDurableCancel(t.Context(), u, run.ID)
			},
			"": func(rt *rapid.T) {
				got, err := f.runs.Get(t.Context(), u, run.ID)
				if err != nil {
					rt.Fatal(err)
				}

				if terminal != "" && got.Status != terminal {
					rt.Fatalf("terminal %s changed to %s", terminal, got.Status)
				}

				if got.Status != "running" {
					terminal = got.Status
				}

				var published int

				_ = f.pool.QueryRow(t.Context(), `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`,
					w.ChatID).
					Scan(&published)

				if published > 1 || got.Status == "succeeded" && published != 1 {
					rt.Fatalf("status=%s publications=%d", got.Status, published)
				}

				model.mu.Lock()
				defer model.mu.Unlock()

				for id, n := range model.calls {
					if n > 2 {
						rt.Fatalf("invocation %s called %d times", id, n)
					}
				}
			},
		})
	})
}
