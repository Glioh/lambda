package durable_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
)

// nodeGuest runs a Code Mode command's guest program in a local node process bridged through the
// sandbox Exchange, standing in for the E2B VM. No VM is created.
func nodeGuest(t *testing.T, execs *atomic.Int32, entered chan<- struct{}) func(
	context.Context, string, sandbox.ExecSpec,
) (sandbox.ExecResult, error) {
	t.Helper()

	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}

	return func(ctx context.Context, _ string, spec sandbox.ExecSpec) (sandbox.ExecResult, error) {
		execs.Add(1)

		_, encoded, _ := strings.Cut(spec.Command, `Buffer.from("`)
		encoded, _, _ = strings.Cut(encoded, `","base64")`)

		script, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return sandbox.ExecResult{}, err
		}

		// The test runs the guest program the service built.
		cmd := exec.CommandContext(ctx, "node", "-e", string(script)) //nolint:gosec // see above
		stdin, _ := cmd.StdinPipe()
		stdout, _ := cmd.StdoutPipe()

		if err := cmd.Start(); err != nil {
			return sandbox.ExecResult{}, err
		}

		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}

		var bridgeErr error

		buf := make([]byte, 4096)

		for {
			n, readErr := stdout.Read(buf)
			if n > 0 && bridgeErr == nil {
				if reply, err := spec.Exchange(ctx, sandbox.Stdout, bytes.Clone(buf[:n])); err != nil {
					bridgeErr = err
					_ = cmd.Process.Kill()
				} else if len(reply) > 0 {
					_, _ = stdin.Write(reply)
				}
			}

			if readErr != nil {
				break
			}
		}

		waitErr := cmd.Wait()

		switch {
		case ctx.Err() != nil:
			// A cancelled guest is a command outcome, not an error.
			return sandbox.ExecResult{Outcome: sandbox.OutcomeCancelled}, nil //nolint:nilerr // see above
		case bridgeErr != nil:
			return sandbox.ExecResult{}, bridgeErr
		}

		if exit, ok := errors.AsType[*exec.ExitError](waitErr); ok {
			return sandbox.ExecResult{Outcome: sandbox.OutcomeCompleted, ExitCode: exit.ExitCode()}, nil
		}

		return sandbox.ExecResult{Outcome: sandbox.OutcomeCompleted}, waitErr
	}
}

// codeModel asks for one Code Mode call, then answers.
type codeModel struct{ code string }

func (m codeModel) Invoke(_ context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
	result := ai.InvocationResult{
		InvocationID: r.InvocationID, AttemptID: r.AttemptID, Usage: ai.Usage{Certainty: ai.UsageFinal},
	}

	if len(r.Messages) == 1 {
		args, _ := json.Marshal(map[string]string{"code": m.code})
		result.Stop = ai.StopToolCalls
		result.ToolCalls = []ai.ToolCall{{ID: "code-1", Name: "codemode", Arguments: args}}

		return result, nil
	}

	result.Stop = ai.StopFinal
	result.Content = []ai.ContentBlock{{Text: "computed"}}

	return result, nil
}

func (e env) codeSandbox(t *testing.T, execs *atomic.Int32, entered chan<- struct{}) *sandboxtest.Fake {
	t.Helper()

	fake := &sandboxtest.Fake{OnExec: nodeGuest(t, execs, entered)}

	sb, err := sandbox.NewService(e.pool, fake, sandbox.Config{
		TemplateID: "test", ConfigVersion: "e2b-restricted-v1", Env: "durable-code",
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	e.runs.SetCodeSandbox(sb)

	return fake
}

// On real Temporal, a Code Mode call is handed off from dispatch to its own activity, runs the
// real guest bootstrap once, and its sandbox is released; guest code and results stay out of
// history.
func TestCodeModeRunsAsItsOwnDurableActivity(t *testing.T) {
	e := newEnv(t)

	var execs atomic.Int32

	fake := e.codeSandbox(t, &execs, nil)
	marker := "GUEST_CANARY_" + strings.Repeat("x", 8)
	model := codeModel{
		code: `const r = tools.invoke("mock.v1.read", {key: "alpha"}); return r.value + " ` + marker + `";`,
	}

	u, run := e.prepared(t, "compute", "zero")
	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{
		Runs: e.runs, ModelFor: func([]byte) (ai.InvocationModel, error) { return model, nil },
	})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" {
		t.Fatalf("status=%s", got)
	}

	if execs.Load() != 1 || len(fake.Live()) != 0 {
		t.Fatalf("execs=%d live=%v", execs.Load(), fake.Live())
	}

	if n := e.count(t, `SELECT count(*) FROM agent_durable_code_executions WHERE run_id=$1 AND state='completed'`,
		run.ID); n != 1 {
		t.Fatalf("completed code records=%d", n)
	}

	if e.historyContains(t, run.ID, marker) || e.historyContains(t, run.ID, "mock alpha") {
		t.Fatal("guest code or result reached Temporal history")
	}

	e.replay(t, run.ID.String())
}

// A workflow started by the pre-amendment code (history captured from f121868, scripted
// scenario "one") still replays: the effect activities are behind workflow.GetVersion.
func TestPreEffectsHistoryStillReplays(t *testing.T) {
	file, err := os.Open("testdata/agent-run-v0-one.json")
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = file.Close() }()

	history, err := client.HistoryFromJSON(file, client.HistoryJSONOptions{})
	if err != nil {
		t.Fatal(err)
	}

	replayHistory(t, history)
}

// replay re-executes the recorded history against the current workflow code: a nondeterministic
// change to the workflow fails here.
func (e env) replay(t *testing.T, runID string) {
	t.Helper()

	history := &historypb.History{}

	iter := e.raw.GetWorkflowHistory(t.Context(), "agent-run/"+runID, "", false,
		enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for iter.HasNext() {
		event, err := iter.Next()
		if err != nil {
			t.Fatal(err)
		}

		history.Events = append(history.Events, event)
	}

	replayHistory(t, history)
}

func replayHistory(t *testing.T, history *historypb.History) {
	t.Helper()

	replayer, err := worker.NewWorkflowReplayerWithOptions(worker.WorkflowReplayerOptions{
		DataConverter: durable.DataConverter(),
	})
	if err != nil {
		t.Fatal(err)
	}

	replayer.RegisterWorkflowWithOptions(durable.AgentRunWorkflow, workflow.RegisterOptions{Name: "agent.run.v1"})

	if err := replayer.ReplayWorkflowHistory(nil, history); err != nil {
		t.Fatalf("replay: %v", err)
	}
}

// The worker running the guest stops mid-execution. Another worker takes the activity over,
// destroys what is left, and ends the run with an explicit unknown effect: the guest ran once
// and no sandbox survives.
func TestCodeModeWorkerLossEndsUnknownWithoutLeak(t *testing.T) {
	e := newEnv(t)

	var execs atomic.Int32

	entered := make(chan struct{}, 1)
	fake := e.codeSandbox(t, &execs, entered)
	model := codeModel{code: "await new Promise(r => setTimeout(r, 60000)); return 1;"}
	acts := &durable.AgentActivities{
		Runs:     e.runs,
		ModelFor: func([]byte) (ai.InvocationModel, error) { return model, nil },
	}

	u, run := e.prepared(t, "compute", "zero")
	stopFirst := e.worker(t, durable.WorkerOptions{StopTimeout: 100 * time.Millisecond}, nil, acts)

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	select {
	case <-entered:
	case <-time.After(60 * time.Second):
		t.Fatal("guest never started")
	}

	stopFirst()

	if got := e.status(t, u, run.ID); got != "running" {
		t.Fatalf("worker shutdown finalized the run: %s", got)
	}

	e.worker(t, durable.WorkerOptions{}, nil, acts)
	e.wait(t, run.ID)

	run2, err := e.runs.Get(t.Context(), u, run.ID)
	if err != nil {
		t.Fatal(err)
	}

	if run2.Status != "incomplete" || !strings.Contains(string(run2.TerminalResult), "code_effect_unknown") {
		t.Fatalf("status=%s result=%s", run2.Status, run2.TerminalResult)
	}

	if execs.Load() != 1 || len(fake.Live()) != 0 {
		t.Fatalf("execs=%d live=%v", execs.Load(), fake.Live())
	}
}
