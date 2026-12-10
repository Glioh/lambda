package durable_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type directory struct{}

func (directory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

type env struct {
	pool     *pgxpool.Pool
	users    *user.Service
	chats    *chat.Service
	projects *project.Service
	runs     *agent.Service
	cfg      config.Temporal
	client   *durable.Client
	raw      client.Client
}

// newEnv needs real PostgreSQL and a real Temporal frontend (apps/api/compose.yaml). Each test
// gets its own task-queue prefix, so concurrent tests never share workers.
func newEnv(t *testing.T) env {
	t.Helper()

	address := os.Getenv("TEST_TEMPORAL_ADDRESS")
	if address == "" {
		t.Skip("TEST_TEMPORAL_ADDRESS is not set")
	}

	namespace := os.Getenv("TEST_TEMPORAL_NAMESPACE")
	if namespace == "" {
		namespace = "default"
	}

	pool := databasetest.New(t)
	projects, credits := project.NewService(pool), usage.NewService(pool)
	chats := chat.NewService(pool, projects, credits)
	cfg := config.Temporal{Address: address, Namespace: namespace, TaskQueuePrefix: "t" + uuid.NewString()[:8]}

	logger := slog.New(slog.DiscardHandler)

	c, err := durable.Dial(t.Context(), cfg, logger)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(c.Close)

	raw, err := client.Dial(client.Options{HostPort: address, Namespace: namespace})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(raw.Close)

	return env{
		pool: pool, users: user.NewService(pool, directory{}, logger), chats: chats, projects: projects,
		runs: agent.NewService(pool, chats), cfg: cfg, client: c, raw: raw,
	}
}

func (e env) prepared(t *testing.T, task, scenario string) (user.User, agent.Run) {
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

	request, _ := json.Marshal(map[string]string{"task": task, "scenario": scenario})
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

// worker runs durable workers until the returned stop is called; stop waits for them.
func (e env) worker(
	t *testing.T,
	opts durable.WorkerOptions,
	jobs []durable.Job,
	acts *durable.AgentActivities,
) func() {
	t.Helper()

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)

	go func() { done <- e.client.RunWorkers(ctx, opts, jobs, acts) }()

	stopped := false
	stop := func() {
		if stopped {
			return
		}

		stopped = true

		cancel()

		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stop)

	return stop
}

func (e env) wait(t *testing.T, runID uuid.UUID) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	_ = e.raw.GetWorkflow(ctx, "agent-run/"+runID.String(), "").Get(ctx, nil)
}

func (e env) status(t *testing.T, u user.User, runID uuid.UUID) string {
	t.Helper()

	run, err := e.runs.Get(t.Context(), u, runID)
	if err != nil {
		t.Fatal(err)
	}

	return run.Status
}

func (e env) count(t *testing.T, query string, args ...any) int {
	t.Helper()

	var n int
	if err := e.pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

func (e env) historyContains(t *testing.T, runID uuid.UUID, needle string) bool {
	t.Helper()

	iter := e.raw.GetWorkflowHistory(t.Context(), "agent-run/"+runID.String(), "", false,
		enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for iter.HasNext() {
		event, err := iter.Next()
		if err != nil {
			t.Fatal(err)
		}

		raw, err := protojson.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}

		if strings.Contains(string(raw), needle) {
			return true
		}
	}

	return false
}

func TestAgentRunWorkflowEndToEndKeepsContentOutOfHistory(t *testing.T) {
	e := newEnv(t)
	canary := "canary-" + uuid.NewString()
	u, run := e.prepared(t, "summarize "+canary, "batch")
	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{Runs: e.runs, ModelFor: agent.ScriptedModelFor})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	// A duplicate start (lost acknowledgement, second API replica) attaches to the same workflow.
	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatalf("duplicate start: %v", err)
	}

	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" {
		t.Fatalf("status=%s", got)
	}

	if n := e.count(t, `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, run.ChatID); n != 1 {
		t.Fatalf("assistant messages=%d", n)
	}

	if n := e.count(
		t,
		`SELECT count(*) FROM agent_tool_executions WHERE run_id = $1 AND state = 'completed'`,
		run.ID,
	); n != 2 {
		t.Fatalf("completed tool executions=%d", n)
	}

	if e.historyContains(t, run.ID, canary) || e.historyContains(t, run.ID, "mock alpha") {
		t.Fatal("task or tool content reached Temporal history")
	}

	// A finished run's workflow ID cannot be reused to execute it again.
	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatalf("start after completion: %v", err)
	}

	if n := e.count(t, `SELECT count(*) FROM agent_attempts WHERE run_id = $1`, run.ID); n != 2 {
		t.Fatalf("attempts after restart attempt=%d", n)
	}
}

type blockingModel struct {
	entered chan struct{}
	calls   atomic.Int32
}

func (m *blockingModel) Invoke(ctx context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
	if m.calls.Add(1) == 1 {
		close(m.entered)
	}

	<-ctx.Done()

	return ai.InvocationResult{
		InvocationID: r.InvocationID, AttemptID: r.AttemptID, Stop: ai.StopCancelled, Cancelled: true,
		Usage: ai.Usage{Certainty: ai.UsageUnknown}, Err: ctx.Err(),
	}, ctx.Err()
}

func TestWorkerLossFailsOverWithoutDuplicatePublication(t *testing.T) {
	e := newEnv(t)
	u, run := e.prepared(t, "task", "zero")
	first := &blockingModel{entered: make(chan struct{})}
	stopFirst := e.worker(t, durable.WorkerOptions{StopTimeout: 100 * time.Millisecond}, nil, &durable.AgentActivities{
		Runs: e.runs, ModelFor: func([]byte) (ai.InvocationModel, error) { return first, nil },
	})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	select {
	case <-first.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("first worker never invoked the model")
	}

	stopFirst()

	if got := e.status(t, u, run.ID); got != "running" {
		t.Fatalf("worker shutdown finalized the run: %s", got)
	}

	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{Runs: e.runs, ModelFor: agent.ScriptedModelFor})
	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" {
		t.Fatalf("status after failover=%s", got)
	}

	if n := e.count(t, `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, run.ChatID); n != 1 {
		t.Fatalf("assistant messages=%d", n)
	}

	if n := e.count(
		t,
		`SELECT count(*) FROM agent_durable_attempts WHERE run_id = $1 AND state = 'unknown'`,
		run.ID,
	); n != 1 {
		t.Fatalf("unknown attempts=%d", n)
	}
}

func TestCancelStopsDurableRun(t *testing.T) {
	e := newEnv(t)
	u, run := e.prepared(t, "task", "one")
	model := &blockingModel{entered: make(chan struct{})}

	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{
		Runs: e.runs, ModelFor: func([]byte) (ai.InvocationModel, error) { return model, nil },
	})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	<-model.entered

	if _, err := e.runs.RequestDurableCancel(t.Context(), u, run.ID); err != nil {
		t.Fatal(err)
	}

	if err := e.client.CancelAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "cancelled" {
		t.Fatalf("status=%s", got)
	}

	if n := e.count(t, `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, run.ChatID); n > 1 {
		t.Fatalf("cancelled publication messages=%d", n)
	}
}

func TestReconcilerStartsLostWorkflowStart(t *testing.T) {
	e := newEnv(t)
	u, run := e.prepared(t, "task", "zero")
	job := e.client.ReconcileAgentRunsJob(e.runs, 0)

	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{Runs: e.runs, ModelFor: agent.ScriptedModelFor})

	// The API committed the durable run but its StartWorkflow call was lost.
	if err := job.Run(t.Context()); err != nil {
		t.Fatal(err)
	}

	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" {
		t.Fatalf("status=%s", got)
	}
}

func TestReconcilerFinalizesRunWhoseWorkflowVanished(t *testing.T) {
	e := newEnv(t)
	u, run := e.prepared(t, "task", "zero")

	if _, err := e.runs.ClaimDurable(t.Context(), run.ID, "lost-workflow-run"); err != nil {
		t.Fatal(err)
	}

	if err := e.client.ReconcileAgentRunsJob(e.runs, 0).Run(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got := e.status(t, u, run.ID); got != "incomplete" {
		t.Fatalf("status=%s", got)
	}
}

func TestPayloadLimitRejectsContent(t *testing.T) {
	converter := durable.DataConverter()

	if _, err := converter.ToPayload(durable.AgentRunInput{RunID: uuid.NewString()}); err != nil {
		t.Fatalf("identifier payload rejected: %v", err)
	}

	if _, err := converter.ToPayloads(strings.Repeat("x", 4096)); err == nil {
		t.Fatal("oversized content payload accepted")
	}
}

func TestMaintenanceScheduleRunsJobOnce(t *testing.T) {
	e := newEnv(t)

	var runs atomic.Int32

	name := "test_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	job := durable.Job{Name: name, Every: time.Hour, Timeout: 10 * time.Second, Run: func(context.Context) error {
		runs.Add(1)
		return nil
	}}

	e.worker(t, durable.WorkerOptions{}, []durable.Job{job}, nil)

	if err := e.client.EnsureSchedules(t.Context(), []durable.Job{job}); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = e.raw.ScheduleClient().GetHandle(context.WithoutCancel(t.Context()), "maintenance/"+name).
			Delete(context.WithoutCancel(t.Context()))
	})

	// Ensuring again updates the existing schedule instead of creating a second scheduler.
	if err := e.client.EnsureSchedules(t.Context(), []durable.Job{job}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(30 * time.Second)
	for runs.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}

	if runs.Load() == 0 {
		t.Fatal("scheduled maintenance job never ran")
	}
}

type tickets struct {
	mu   sync.Mutex
	keys map[uuid.UUID]bool
}

func (b *tickets) Write(_ context.Context, key, _ uuid.UUID, _ json.RawMessage) (json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.keys[key] = true

	return json.RawMessage(`{"id":"T-1"}`), nil
}

// writeThenFinish requests one gated write, then answers once a tool result is present.
type writeThenFinish struct{}

func (writeThenFinish) Invoke(_ context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
	out := ai.InvocationResult{
		InvocationID: r.InvocationID,
		AttemptID:    r.AttemptID,
		Usage:        ai.Usage{Certainty: ai.UsageFinal},
	}

	if r.Messages[len(r.Messages)-1].ToolResult == nil {
		out.Stop = ai.StopToolCalls
		out.ToolCalls = []ai.ToolCall{
			{ID: "w1", Name: "mock.v1.write", Arguments: json.RawMessage(`{"title":"Disk full"}`)},
		}

		return out, nil
	}

	out.Stop = ai.StopFinal
	out.Content = []ai.ContentBlock{{Text: "filed"}}

	return out, nil
}

func TestApprovalSignalResumesWaitingWorkflow(t *testing.T) {
	e := newEnv(t)
	backend := &tickets{keys: map[uuid.UUID]bool{}}
	e.runs.SetWriteBackend(backend)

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

	request := json.RawMessage(`{"task":"file a ticket"}`)

	run, _, err := e.runs.Start(t.Context(), u, w.ChatID, "approval", agent.WriteConfig, request)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.runs.PrepareDurable(t.Context(), u, run.ID, "approval", request); err != nil {
		t.Fatal(err)
	}

	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{
		Runs: e.runs, ModelFor: func([]byte) (ai.InvocationModel, error) { return writeThenFinish{}, nil },
	})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	var pending agent.Approval

	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		approvals, err := e.runs.ListApprovals(t.Context(), u, run.ID)
		if err != nil {
			t.Fatal(err)
		}

		if len(approvals) == 1 {
			pending = approvals[0]
			break
		}
	}

	if pending.State != "pending" || len(backend.keys) != 0 {
		t.Fatalf("approval=%+v writes=%d", pending, len(backend.keys))
	}

	if _, err := e.runs.DecideApproval(t.Context(), u, run.ID, pending.ID, true, pending.ArgumentDigest); err != nil {
		t.Fatal(err)
	}

	if err := e.client.SignalApproval(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" || len(backend.keys) != 1 {
		t.Fatalf("status=%s writes=%d", got, len(backend.keys))
	}
}
