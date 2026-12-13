package durable_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	enumspb "go.temporal.io/api/enums/v1"
	taskqueuepb "go.temporal.io/api/taskqueue/v1"
	"go.temporal.io/api/workflowservice/v1"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai/mockllm"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type mixedOperation struct {
	Phase        string             `json:"phase"`
	Class        string             `json:"class"`
	User         uuid.UUID          `json:"user_id"`
	Run          uuid.UUID          `json:"run_id,omitempty"`
	Chat         uuid.UUID          `json:"chat_id"`
	At           time.Time          `json:"at"`
	LatencyMS    float64            `json:"latency_ms"`
	FirstTokenMS float64            `json:"first_token_ms,omitempty"`
	FirstToolMS  float64            `json:"first_tool_reservation_ms,omitempty"`
	Status       string             `json:"status,omitempty"`
	Decision     string             `json:"decision,omitempty"`
	Error        string             `json:"error,omitempty"`
	Activities   []baselineActivity `json:"activities,omitempty"`
}

type mixedSampler struct {
	Resource      mixedResource    `json:"resource"`
	DBConnections int              `json:"db_connections"`
	DBBytes       int64            `json:"db_bytes"`
	Backlog       map[string]int64 `json:"approximate_backlog"`
}

func (e env) mixedSample(ctx context.Context, t *testing.T) mixedSampler {
	t.Helper()

	s := mixedSampler{Resource: mixedResourceNow(e.pool), Backlog: map[string]int64{}}
	if err := e.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_stat_activity WHERE datname=current_database()), pg_database_size(current_database())`).
		Scan(&s.DBConnections, &s.DBBytes); err != nil {
		t.Fatal(err)
	}

	for name, kind := range map[string]enumspb.TaskQueueType{"workflow": enumspb.TASK_QUEUE_TYPE_WORKFLOW, "activity": enumspb.TASK_QUEUE_TYPE_ACTIVITY} {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := e.raw.WorkflowService().
			DescribeTaskQueue(ctx, &workflowservice.DescribeTaskQueueRequest{Namespace: e.cfg.Namespace, TaskQueue: &taskqueuepb.TaskQueue{Name: e.cfg.TaskQueuePrefix + "-agent"}, TaskQueueType: kind, ReportStats: true})

		cancel()

		if err != nil {
			t.Fatal(err)
		}

		if res.GetStats() == nil {
			t.Fatal("Temporal did not return requested task-queue statistics")
		}

		s.Backlog[name] = res.GetStats().GetApproximateBacklogCount()
	}

	return s
}

func (e env) mixedRun(t *testing.T, u user.User, class string, write bool) baselineRun {
	t.Helper()

	w, err := e.chats.Start(t.Context(), u, "prompt", "")
	if err != nil {
		t.Fatal(err)
	}

	r := baselineRun{owner: u, run: agent.Run{ChatID: w.ChatID}}
	if class == "chat" {
		return r
	}

	if _, err := e.pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id=NULL WHERE id=$1`,
		w.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	scenario, cfg := "one", "mock-v1"
	if write {
		cfg = agent.WriteConfig
	}

	r.request = []byte(fmt.Sprintf(`{"task":"benchmark task","scenario":%q}`, scenario))
	if write {
		r.request = []byte(`{"task":"benchmark write task"}`)
	}

	r.key = uuid.NewString()

	r.run, _, err = e.runs.Start(t.Context(), u, w.ChatID, r.key, cfg, r.request)
	if err != nil {
		t.Fatal(err)
	}

	if class == "durable" {
		if _, err := e.runs.PrepareDurable(t.Context(), u, r.run.ID, r.key, r.request); err != nil {
			t.Fatal(err)
		}
	}

	return r
}

func (e env) mixedDecision(ctx context.Context, r baselineRun, decision string) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		approvals, err := e.runs.ListApprovals(ctx, r.owner, r.run.ID)
		if err != nil {
			return err
		}

		if len(approvals) == 1 && approvals[0].State == "pending" {
			a := approvals[0]
			if decision == "expire" {
				// Accelerate the existing expiry guard in this disposable database, then wake dispatch.
				_, err = e.pool.Exec(
					ctx,
					`UPDATE agent_approvals SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`,
					a.ID,
				)
			} else {
				_, err = e.runs.DecideApproval(ctx, r.owner, r.run.ID, a.ID, decision == "approve", a.ArgumentDigest)
			}

			if err != nil {
				return err
			}

			return e.client.SignalApproval(ctx, r.run.ID)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (e env) mixedExecute(
	t *testing.T,
	completion *chat.Completion,
	r baselineRun,
	class, decision string,
) mixedOperation {
	t.Helper()

	op := mixedOperation{
		Class:    class,
		User:     r.owner.ID,
		Run:      r.run.ID,
		Chat:     r.run.ChatID,
		At:       time.Now().UTC(),
		Decision: decision,
	}
	began := time.Now()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	ctx = telemetry.WithLogger(ctx, slog.New(slog.DiscardHandler))

	var err error

	switch class {
	case "chat":
		var execute func(context.Context, func(chat.Event) bool) error

		execute, err = completion.Prepare(ctx, r.owner, r.run.ChatID)
		if err == nil {
			err = execute(ctx, func(event chat.Event) bool {
				if event.Kind == "token" && op.FirstTokenMS == 0 {
					op.FirstTokenMS = baselineMS(time.Since(began))
				}

				if event.Kind == "error" {
					op.Error = event.Code
				}

				return true
			})
		}
	case "request":
		model, modelErr := mixedModelFor(r.request)

		err = modelErr
		if err == nil {
			_, err = e.runs.Execute(ctx, r.owner, r.run.ID, r.key, r.request, model)
		}
	case "durable":
		_, err = e.client.StartAgentRun(ctx, r.run.ID)
		if err == nil && decision != "" {
			err = e.mixedDecision(ctx, r, decision)
		}

		if err == nil {
			err = e.baselineWait(ctx, r.run.ID)
		}
	}

	op.LatencyMS = baselineMS(time.Since(began))
	if err != nil {
		op.Error = err.Error()
	}

	if class == "durable" {
		op.Activities = e.baselineHistory(t, r.run.ID).Activities
	}

	if class != "chat" {
		if err := e.pool.QueryRow(ctx, `SELECT status FROM agent_runs WHERE id=$1`, r.run.ID).
			Scan(&op.Status); err != nil {
			t.Error(err)
		}

		if err := e.pool.QueryRow(ctx, `SELECT coalesce(extract(epoch FROM (min(created_at)-$2::timestamptz))*1000,0)::float8 FROM agent_tool_executions WHERE run_id=$1`, r.run.ID, op.At).
			Scan(&op.FirstToolMS); err != nil {
			t.Error(err)
		}
	}

	if op.Error != "" {
		t.Errorf("%s execution: %s", class, op.Error)
	}

	return op
}

func mixedDuration(t *testing.T, key string, fallback time.Duration) time.Duration {
	t.Helper()

	if value := os.Getenv(key); value != "" {
		d, err := time.ParseDuration(value)
		if err != nil || d <= 0 {
			t.Fatalf("invalid %s=%q", key, value)
		}

		return d
	}

	return fallback
}

// TestMixedSoak is opt-in: by default 2m Chat, 30m mixed, then 2m Chat with identical pacing.
func TestMixedSoak(t *testing.T) {
	if os.Getenv("MIXED_SOAK") != "1" {
		t.Skip("MIXED_SOAK=1 required")
	}

	e := newEnv(t)
	out := os.Getenv("DURABLE_BENCH_OUT")
	if out == "" {
		t.Fatal("DURABLE_BENCH_OUT required")
	}
	//nolint:gosec // Operator-selected raw evidence directory.
	if err := os.MkdirAll(out, 0o750); err != nil {
		t.Fatal(err)
	}

	ledger := &mixedLedger{calls: map[string]int{}}

	backend := httptest.NewServer(http.HandlerFunc(ledger.serve))
	defer backend.Close()

	e.runs.SetWriteBackend(mixedBackend{backend.URL})

	mock := httptest.NewServer(
		mockllm.New(
			mockllm.Config{TTFT: 300 * time.Millisecond, ITL: 20 * time.Millisecond, TokensMin: 80, TokensMax: 80},
		),
	)
	defer mock.Close()

	model := openai.NewModel(mock.Client(), "mock", mock.URL+"/v1", "mock")

	completion := chat.NewCompletion(e.chats, model, nil, time.Minute, time.Minute)
	users := make([]user.User, 50)
	for i := range users {
		u, err := e.users.Provision(t.Context(), "mixed_"+uuid.NewString())
		if err != nil {
			t.Fatal(err)
		}

		if _, err := e.pool.Exec(t.Context(), `UPDATE users SET plan='pro' WHERE id=$1`, u.ID); err != nil {
			t.Fatal(err)
		}

		u.Plan = "pro"
		users[i] = u
	}

	stable := e.mixedProcess(t.Context(), t, backend.URL, filepath.Join(out, "worker-stable.jsonl"))
	restarting := e.mixedProcess(t.Context(), t, backend.URL, filepath.Join(out, "worker-restart-0.jsonl"))

	operations := mixedFile(t, filepath.Join(out, "operations.jsonl"))
	defer func() { _ = operations.Close() }()

	resources := mixedFile(t, filepath.Join(out, "resources.jsonl"))
	defer func() { _ = resources.Close() }()

	var mu sync.Mutex

	duration := mixedDuration(t, "MIXED_SOAK_DURATION", 30*time.Minute)
	control := mixedDuration(t, "MIXED_CONTROL_DURATION", 2*time.Minute)
	restartInterval := mixedDuration(t, "MIXED_RESTART_INTERVAL", 2*time.Minute)
	meta := map[string]any{
		"source":              "30d6a69",
		"users":               50,
		"chat_lanes":          30,
		"request_lanes":       10,
		"durable_lanes":       10,
		"lane_period_seconds": 5,
		"model_delay_ms":      200,
		"write_every_durable": 10,
		"duration_seconds":    duration.Seconds(),
		"control_seconds":     control.Seconds(),
		"queue":               e.cfg.TaskQueuePrefix + "-agent",
		"database":            e.pool.Config().ConnConfig.Database,
	}
	baselineSave(t, "mixed-config", meta)

	for _, phase := range []struct {
		name     string
		duration time.Duration
	}{{"before", control}, {"mixed", duration}, {"after", control}} {
		t.Logf("phase %s starting at %s", phase.name, time.Now().UTC().Format(time.RFC3339))
		ctx, cancel := context.WithCancel(t.Context())

		var monitors sync.WaitGroup
		monitors.Go(func() {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()

			for {
				s := e.mixedSample(context.WithoutCancel(ctx), t)
				if err := json.NewEncoder(resources).
					Encode(map[string]any{"phase": phase.name, "sample": s}); err != nil {
					t.Error(err)
				}

				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})

		if phase.name == "mixed" {
			monitors.Go(func() {
				ticker := time.NewTicker(restartInterval)
				defer ticker.Stop()

				for n := 1; ; n++ {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
					}

					mode := "graceful"
					if n%2 == 0 {
						mode = "kill"

						restarting.kill()
					} else {
						restarting.stop()
					}

					t.Logf("restart %d %s at %s", n, mode, time.Now().UTC().Format(time.RFC3339))
					restarting = e.mixedProcess(
						context.WithoutCancel(ctx),
						t,
						backend.URL,
						filepath.Join(out, fmt.Sprintf("worker-restart-%d.jsonl", n)),
					)
				}
			})
		}

		began := time.Now()
		deadline := began.Add(phase.duration)

		var clients sync.WaitGroup

		for lane, u := range users {
			class := "chat"
			if lane >= 30 && lane < 40 {
				class = "request"
			}

			if lane >= 40 {
				class = "durable"
			}

			if phase.name != "mixed" && class != "chat" {
				continue
			}

			clients.Go(func() {
				for iteration := 0; ; iteration++ {
					next := began.Add(time.Duration(lane)*100*time.Millisecond + time.Duration(iteration)*5*time.Second)
					if !next.Before(deadline) {
						return
					}

					timer := time.NewTimer(time.Until(next))
					select {
					case <-t.Context().Done():
						timer.Stop()
						return
					case <-timer.C:
					}

					decision := ""
					if class == "durable" && iteration%10 == 0 {
						decision = []string{"approve", "deny", "expire"}[(iteration/10+lane)%3]
					}

					// Replenish fixture credits outside execution timing; Pro grants only 100.
					if iteration%50 == 0 {
						if _, err := e.pool.Exec(
							t.Context(),
							`DELETE FROM credit_usage WHERE user_id=$1`,
							u.ID,
						); err != nil {
							t.Fatal(err)
						}
					}

					r := e.mixedRun(t, u, class, decision != "")
					op := e.mixedExecute(t, completion, r, class, decision)
					op.Phase = phase.name

					mu.Lock()
					if err := json.NewEncoder(operations).Encode(op); err != nil {
						t.Error(err)
					}
					mu.Unlock()
				}
			})
		}

		clients.Wait()
		cancel()
		monitors.Wait()
		baselineSave(
			t,
			"phase-"+phase.name,
			map[string]any{
				"started":           began.UTC(),
				"elapsed_ms":        baselineMS(time.Since(began)),
				"scheduled_seconds": phase.duration.Seconds(),
			},
		)
	}

	stable.stop()
	restarting.stop()
	ledger.mu.Lock()
	baselineSave(t, "write-ledger", ledger.calls)
	ledger.mu.Unlock()
	e.mixedVerify(t, ledger)
}

func (e env) mixedVerify(t *testing.T, ledger *mixedLedger) {
	t.Helper()

	checks := map[string]int{}
	queries := map[string]string{
		"nonterminal_runs":          `SELECT count(*) FROM agent_runs WHERE status='running'`,
		"publication_violations":    `SELECT count(*) FROM agent_runs r WHERE r.status='succeeded' AND (SELECT count(*) FROM messages m WHERE m.chat_id=r.chat_id AND m.role='assistant')<>1`,
		"tool_count_violations":     `SELECT count(*) FROM agent_runs r WHERE r.status='succeeded' AND (SELECT count(*) FROM agent_tool_executions x WHERE x.run_id=r.id AND x.state='completed')<>1`,
		"duplicate_completed_calls": `SELECT count(*) FROM (SELECT 1 FROM agent_tool_executions WHERE state='completed' GROUP BY run_id,invocation_id,provider_call_id HAVING count(*)>1) d`,
		"bad_chat_completions":      `SELECT count(*) FROM messages WHERE role='assistant' AND generation_id IS NOT NULL AND completion_status<>'complete'`,
		"pending_approvals":         `SELECT count(*) FROM agent_approvals WHERE state IN ('pending','approved')`,
	}
	for name, query := range queries {
		checks[name] = e.count(t, query)
		if checks[name] != 0 {
			t.Errorf("%s=%d", name, checks[name])
		}
	}

	statuses := map[string]int{}

	rows, err := e.pool.Query(t.Context(), `SELECT status,count(*) FROM agent_runs GROUP BY status`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			status string
			count  int
		)
		if err := rows.Scan(&status, &count); err != nil {
			t.Fatal(err)
		}

		statuses[status] = count
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	approvals := map[string]int{}
	for _, state := range []string{"consumed", "denied", "expired"} {
		approvals[state] = e.count(t, `SELECT count(*) FROM agent_approvals WHERE state=$1`, state)
		if approvals[state] == 0 {
			t.Errorf("missing approval outcome %s", state)
		}
	}

	ledger.mu.Lock()
	defer ledger.mu.Unlock()

	if len(ledger.calls) != approvals["consumed"] {
		t.Errorf("write effects=%d consumed approvals=%d", len(ledger.calls), approvals["consumed"])
	}

	for key := range ledger.calls {
		if e.count(
			t,
			`SELECT count(*) FROM agent_tool_executions x JOIN agent_approvals a ON a.run_id=x.run_id AND a.invocation_id=x.invocation_id AND a.provider_call_id=x.provider_call_id WHERE x.execution_id=$1 AND x.state='completed' AND a.state='consumed'`,
			key,
		) != 1 {
			t.Errorf("write key %s has no approved completed call", key)
		}
	}

	baselineSave(
		t,
		"verification",
		map[string]any{
			"checks":        checks,
			"statuses":      statuses,
			"approvals":     approvals,
			"write_effects": len(ledger.calls),
		},
	)
}
