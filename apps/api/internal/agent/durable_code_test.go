package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent/internal/agentdb"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// localNode runs the guest program a Code Mode command carries in a local node process and
// bridges its stdio through the sandbox Exchange, as the E2B adapter does. No VM is created.
func localNode(t *testing.T, execs *atomic.Int32, entered chan<- struct{}) func(
	context.Context, string, sandbox.ExecSpec,
) (sandbox.ExecResult, error) {
	t.Helper()

	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}

	return func(ctx context.Context, _ string, spec sandbox.ExecSpec) (sandbox.ExecResult, error) {
		execs.Add(1)

		_, encoded, ok := strings.Cut(spec.Command, `Buffer.from("`)
		encoded, _, ok2 := strings.Cut(encoded, `","base64")`)

		script, err := base64.StdEncoding.DecodeString(encoded)
		if !ok || !ok2 || err != nil {
			return sandbox.ExecResult{}, errors.New("no guest program in command")
		}

		// The test runs the guest program the service built.
		cmd := exec.CommandContext(ctx, "node", "-e", string(script)) //nolint:gosec // see above
		stdin, _ := cmd.StdinPipe()
		stdout, _ := cmd.StdoutPipe()

		if err := cmd.Start(); err != nil {
			return sandbox.ExecResult{}, err
		}

		if entered != nil {
			entered <- struct{}{}
		}

		var bridgeErr error

		buf := make([]byte, 4096)

		for {
			n, readErr := stdout.Read(buf)
			if n > 0 && bridgeErr == nil {
				reply, err := spec.Exchange(ctx, sandbox.Stdout, bytes.Clone(buf[:n]))
				if err != nil {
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

		if ctx.Err() != nil {
			// A cancelled guest is a command outcome, not an error.
			return sandbox.ExecResult{Outcome: sandbox.OutcomeCancelled}, nil //nolint:nilerr // see above
		}

		if bridgeErr != nil {
			return sandbox.ExecResult{}, bridgeErr
		}

		if exit, ok := errors.AsType[*exec.ExitError](waitErr); ok {
			return sandbox.ExecResult{Outcome: sandbox.OutcomeCompleted, ExitCode: exit.ExitCode()}, nil
		}

		return sandbox.ExecResult{Outcome: sandbox.OutcomeCompleted}, waitErr
	}
}

// mulberry32 mirrors the determinism prelude's PRNG.
func mulberry32(seed uint32) float64 {
	a := seed + 0x6d2b79f5
	t := a
	t = (t ^ (t >> 15)) * (t | 1)
	t ^= t + (t^(t>>7))*(t|61)

	return float64(t^(t>>14)) / 4294967296
}

type codeEnv struct {
	f     boundaryFixture
	fake  *sandboxtest.Fake
	sb    *sandbox.Service
	execs *atomic.Int32
	u     user.User
	run   Run
	epoch int64
}

const durableCodeProgram = `const r = tools.invoke("mock.v1.read", {key: "alpha"});` +
	`return {v: r.value, x: Math.random(), t: Date.now(), d: new Date().getTime(),` +
	` u: require("node:crypto").randomUUID()};`

// newCodeEnv prepares a durable run whose committed step 1 asks for one Code Mode call.
func newCodeEnv(t *testing.T, entered chan<- struct{}) codeEnv {
	t.Helper()

	f := newBoundaryFixture(t)
	execs := &atomic.Int32{}
	fake := &sandboxtest.Fake{}
	fake.OnExec = localNode(t, execs, entered)

	sb, err := sandbox.NewService(
		f.pool, fake, sandbox.Config{TemplateID: "test", ConfigVersion: "e2b-restricted-v1", Env: "test"},
		slog.New(slog.DiscardHandler),
	)
	if err != nil {
		t.Fatal(err)
	}

	f.runs.SetCodeSandbox(sb)

	u, run := f.durableRun(t, "mock-v1", "compute")

	claim, err := f.runs.ClaimDurable(t.Context(), run.ID, "wf-code")
	if err != nil {
		t.Fatal(err)
	}

	args, _ := json.Marshal(map[string]string{"code": durableCodeProgram})

	model := codeInvocation(func(_ context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
		return ai.InvocationResult{
			InvocationID: r.InvocationID, AttemptID: r.AttemptID, Usage: ai.Usage{Certainty: ai.UsageFinal},
			Stop: ai.StopToolCalls, ToolCalls: []ai.ToolCall{{ID: "code-1", Name: codeToolName, Arguments: args}},
		}, nil
	})

	if out, err := f.runs.StepDurable(t.Context(), run.ID, claim.Epoch, 1, staticModel(model)); err != nil ||
		out.Calls != 1 {
		t.Fatalf("step 1=%+v err=%v", out, err)
	}

	if out, err := f.runs.DispatchDurable(t.Context(), run.ID, claim.Epoch, 1); err != nil || !out.AwaitCode {
		t.Fatalf("dispatch must hand Code Mode off: %+v err=%v", out, err)
	}

	return codeEnv{f: f, fake: fake, sb: sb, execs: execs, u: u, run: run, epoch: claim.Epoch}
}

func (e codeEnv) record(t *testing.T) agentdb.AgentDurableCodeExecution {
	t.Helper()

	row, err := e.f.runs.q.GetAgentDurableCode(t.Context(), agentdb.GetAgentDurableCodeParams{
		RunID: e.run.ID, InvocationID: durableInvocationID(e.run.ID, 1), ProviderCallID: "code-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	return row
}

func (e codeEnv) result(t *testing.T) map[string]any {
	t.Helper()

	var raw []byte
	if err := e.f.pool.QueryRow(t.Context(),
		`SELECT result FROM agent_tool_executions WHERE run_id=$1 AND tool_name='codemode' AND state='completed'`,
		e.run.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}

	var out struct {
		Value map[string]any `json:"value"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}

	return out.Value
}

func (e codeEnv) assertPinned(t *testing.T) {
	t.Helper()

	row, got := e.record(t), e.result(t)
	want := mulberry32(uint32(row.Seed)) //nolint:gosec // The seed column is 0..2^32-1.

	if got["v"] != "mock alpha" || got["x"] != want || got["t"] != float64(row.ClockMs) ||
		got["d"] != float64(row.ClockMs) {
		t.Fatalf("guest result %v not pinned to seed=%d clock=%d (want x=%v)", got, row.Seed, row.ClockMs, want)
	}
}

// A durable Code Mode call runs the real guest bootstrap with its PRNG and clocks pinned to
// recorded values. A lost acknowledgement replays the committed result without a second
// execution, and the run's sandbox is released.
func TestDurableCodeModeRecordsInputsAndReplays(t *testing.T) {
	e := newCodeEnv(t, nil)

	if out, err := e.f.runs.CodeDurable(t.Context(), e.run.ID, e.epoch, 1); err != nil || out.Terminal {
		t.Fatalf("code=%+v err=%v result=%s", out, err, e.f.runStatus(t, e.u, e.run.ID).TerminalResult)
	}

	if row := e.record(t); row.State != "completed" || row.Attempts != 1 || !row.SandboxAllocationID.Valid {
		t.Fatalf("record=%+v", row)
	}

	e.assertPinned(t)

	if out, err := e.f.runs.CodeDurable(t.Context(), e.run.ID, e.epoch, 1); err != nil || out.Terminal ||
		e.execs.Load() != 1 {
		t.Fatalf("replay=%+v execs=%d err=%v", out, e.execs.Load(), err)
	}

	if out, err := e.f.runs.DispatchDurable(t.Context(), e.run.ID, e.epoch, 1); err != nil || out.AwaitCode {
		t.Fatalf("dispatch after code=%+v err=%v", out, err)
	}

	if live := e.fake.Live(); len(live) != 0 {
		t.Fatalf("sandboxes left running: %v", live)
	}

	// A zombie from an older epoch can neither execute nor classify the call.
	if _, err := e.f.runs.CodeDurable(t.Context(), e.run.ID, e.epoch-1, 1); !errors.Is(err, ErrDurableEpoch) {
		t.Fatalf("stale epoch err=%v", err)
	}
}

// The worker dies while the guest runs and the sandbox teardown also fails. The next attempt
// destroys the leftover sandbox, sees that the run's one sandbox was spent, and ends the run
// with an explicit unknown effect; the guest never runs twice.
func TestDurableCodeWorkerLossIsUnknownAndLeaksNoSandbox(t *testing.T) {
	entered := make(chan struct{}, 1)
	e := newCodeEnv(t, entered)

	// Every teardown during the lost attempt fails; the provider recovers before the retry.
	var failDestroy atomic.Bool

	failDestroy.Store(true)

	e.fake.DestroyErr = func(string) error {
		if failDestroy.Load() {
			return sandboxtest.ErrInjected
		}

		return nil
	}

	slow, _ := json.Marshal(map[string]string{"code": "await new Promise(r => setTimeout(r, 60000)); return 1;"})
	if _, err := e.f.pool.Exec(t.Context(), `
		UPDATE agent_attempts SET result = jsonb_set(result, '{tool_calls,0,Arguments}', $2::jsonb)
		WHERE run_id = $1`, e.run.ID, string(slow)); err != nil {
		t.Fatal(err)
	}

	lost, cancel := context.WithCancelCause(t.Context())

	go func() {
		select {
		case <-entered:
			cancel(ErrExecutorLost)
		case <-time.After(30 * time.Second):
		}
	}()

	if _, err := e.f.runs.CodeDurable(lost, e.run.ID, e.epoch, 1); err == nil {
		t.Fatal("lost worker reported a code outcome")
	}

	if got := e.f.runStatus(t, e.u, e.run.ID); got.Status != "running" {
		t.Fatalf("worker loss finalized the run: %s", got.Status)
	}

	if len(e.fake.Live()) != 1 {
		t.Fatalf("expected the failed teardown to leave the sandbox: %v", e.fake.Live())
	}

	failDestroy.Store(false)

	if out, err := e.f.runs.CodeDurable(t.Context(), e.run.ID, e.epoch, 1); err != nil || !out.Terminal {
		t.Fatalf("retry=%+v err=%v", out, err)
	}

	got := e.f.runStatus(t, e.u, e.run.ID)
	if got.Status != "incomplete" || !strings.Contains(string(got.TerminalResult), "code_effect_unknown") {
		t.Fatalf("status=%s result=%s", got.Status, got.TerminalResult)
	}

	if live, row := e.fake.Live(), e.record(t); len(live) != 0 || e.execs.Load() != 1 || row.State != "unknown" {
		t.Fatalf("live=%v execs=%d record=%s", live, e.execs.Load(), row.State)
	}
}

// The worker died after recording the call and reserving it but before any sandbox existed. No
// guest ran, so the next attempt retries once under the recorded seed and clock.
func TestDurableCodeRetriesWhenNoSandboxWasAllocated(t *testing.T) {
	e := newCodeEnv(t, nil)

	d, err := e.f.runs.fenceDurable(t.Context(), e.run.ID, e.epoch)
	if err != nil {
		t.Fatal(err)
	}

	key := agentdb.GetAgentDurableCodeParams{
		RunID: e.run.ID, InvocationID: durableInvocationID(e.run.ID, 1), ProviderCallID: "code-1",
	}
	if created, err := e.f.runs.beginDurableCode(t.Context(), d, key, durableCodeProgram); err != nil || !created {
		t.Fatalf("begin created=%v err=%v", created, err)
	}

	h, err := e.f.runs.durableHistory(t.Context(), d, 1)
	if err != nil {
		t.Fatal(err)
	}

	record := h.steps[1]
	call := record.result.ToolCalls[0]
	digest, _ := canonicalToolArgumentDigest(call)
	digestBytes, _ := hex.DecodeString(digest)

	if _, _, err := e.f.runs.reserveToolExecution(
		t.Context(), d.scope, record.invocationID, record.attemptID, call, codeDescriptor(), uuid.New(), digestBytes,
	); err != nil {
		t.Fatal(err)
	}

	before := e.record(t)

	if out, err := e.f.runs.CodeDurable(t.Context(), e.run.ID, e.epoch, 1); err != nil || out.Terminal {
		t.Fatalf("retry=%+v err=%v result=%s", out, err, e.f.runStatus(t, e.u, e.run.ID).TerminalResult)
	}

	after := e.record(t)
	if after.State != "completed" || after.Attempts != 2 || after.Seed != before.Seed ||
		after.ClockMs != before.ClockMs ||
		e.execs.Load() != 1 {
		t.Fatalf("after=%+v before=%+v execs=%d", after, before, e.execs.Load())
	}

	e.assertPinned(t)
}
