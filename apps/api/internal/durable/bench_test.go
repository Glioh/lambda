package durable_test

// Opt-in local-service baseline. No provider, sandbox or paid service is contacted.
import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func baselineEnv(t *testing.T) env {
	t.Helper()

	if os.Getenv("DURABLE_BENCH") != "1" {
		t.Skip("DURABLE_BENCH=1 is required for the capacity baseline")
	}

	return newEnv(t)
}

type baselineModel struct {
	inner ai.InvocationModel
	delay time.Duration
}

func (m baselineModel) Invoke(ctx context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
	if m.delay > 0 {
		timer := time.NewTimer(m.delay)
		defer timer.Stop()

		select {
		case <-timer.C:
		case <-ctx.Done():
			return ai.InvocationResult{}, ctx.Err()
		}
	}

	return m.inner.Invoke(ctx, req)
}

func baselineModelFor(delay time.Duration) func([]byte) (ai.InvocationModel, error) {
	return func(request []byte) (ai.InvocationModel, error) {
		m, err := agent.ScriptedModelFor(request)
		return baselineModel{inner: m, delay: delay}, err
	}
}

type baselineRun struct {
	owner   user.User
	run     agent.Run
	key     string
	request []byte
}

func (e env) baselineRun(t *testing.T, scenario string, detached bool) baselineRun {
	t.Helper()

	u, err := e.users.Provision(t.Context(), "baseline_"+uuid.NewString())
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

	request, err := json.Marshal(map[string]string{"task": "benchmark task", "scenario": scenario})
	if err != nil {
		t.Fatal(err)
	}

	key := "baseline-" + uuid.NewString()

	run, _, err := e.runs.Start(t.Context(), u, w.ChatID, key, "mock-v1", request)
	if err != nil {
		t.Fatal(err)
	}

	if detached {
		if _, err := e.runs.PrepareDurable(t.Context(), u, run.ID, key, request); err != nil {
			t.Fatal(err)
		}
	}

	return baselineRun{owner: u, run: run, key: key, request: request}
}

func (e env) baselineComplete(ctx context.Context, r baselineRun) error {
	if _, err := e.client.StartAgentRun(ctx, r.run.ID); err != nil {
		return err
	}

	return e.baselineWait(ctx, r.run.ID)
}

func (e env) baselineWait(ctx context.Context, id uuid.UUID) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	return e.raw.GetWorkflow(ctx, "agent-run/"+id.String(), "").Get(ctx, nil)
}

type baselineDistribution struct {
	N   int       `json:"n"`
	P50 float64   `json:"p50_ms"`
	P95 float64   `json:"p95_ms"`
	P99 float64   `json:"p99_ms"`
	Raw []float64 `json:"raw_ms"`
}

func baselineMS(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func baselineSummary(samples []time.Duration) baselineDistribution {
	out := baselineDistribution{N: len(samples), Raw: make([]float64, len(samples))}
	for i, sample := range samples {
		out.Raw[i] = baselineMS(sample)
	}

	ordered := slices.Clone(out.Raw)
	slices.Sort(ordered)

	if len(ordered) > 0 {
		rank := func(p float64) float64 { return ordered[int(math.Ceil(float64(len(ordered))*p))-1] }
		out.P50, out.P95, out.P99 = rank(.5), rank(.95), rank(.99)
	}

	return out
}

func TestDurableBaselineSummary(t *testing.T) {
	var samples []time.Duration
	for i := 100; i >= 1; i-- {
		samples = append(samples, time.Duration(i)*time.Millisecond)
	}

	got := baselineSummary(samples)
	if got.N != 100 || got.P50 != 50 || got.P95 != 95 || got.P99 != 99 || got.Raw[0] != 100 {
		t.Fatalf("nearest-rank summary or raw order: %+v", got)
	}
}

func baselineSave(t *testing.T, name string, result any) {
	t.Helper()

	dir := os.Getenv("DURABLE_BENCH_OUT")
	if dir == "" {
		t.Fatal("DURABLE_BENCH_OUT must name the raw-results directory")
	}

	doc := map[string]any{
		"recorded_at": time.Now().UTC(), "go": runtime.Version(), "goos": runtime.GOOS,
		"goarch": runtime.GOARCH, "cpus": runtime.NumCPU(), "results": result,
	}

	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	//nolint:gosec // The operator deliberately selects the local evidence directory through the environment.
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}

	//nolint:gosec // Names are fixed by test callers; the evidence directory is operator-controlled.
	if err := os.WriteFile(filepath.Join(dir, name+".json"), append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

type baselineActivity struct {
	Type        string  `json:"type"`
	QueueMS     float64 `json:"queue_ms"`
	ExecutionMS float64 `json:"execution_ms"`
	InputBytes  int     `json:"input_bytes"`
	ResultBytes int     `json:"result_bytes"`
	Attempt     int32   `json:"attempt"`
}

type baselineHistory struct {
	RunID        uuid.UUID          `json:"run_id"`
	Events       int                `json:"events"`
	HistoryBytes int                `json:"history_proto_bytes"`
	PayloadBytes []int              `json:"individual_payload_proto_bytes"`
	Activities   []baselineActivity `json:"activities"`
}

func (e env) baselineHistory(t *testing.T, id uuid.UUID) baselineHistory {
	t.Helper()

	h := baselineHistory{RunID: id}

	type activityTimes struct {
		scheduled, started time.Time
		measurement        baselineActivity
	}

	times := map[int64]*activityTimes{}
	addPayload := func(ps *commonpb.Payloads) int {
		size := 0

		for _, p := range ps.GetPayloads() {
			n := proto.Size(p)
			h.PayloadBytes = append(h.PayloadBytes, n)
			size += n
		}

		return size
	}

	it := e.raw.GetWorkflowHistory(
		t.Context(),
		"agent-run/"+id.String(),
		"",
		false,
		enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT,
	)
	for it.HasNext() {
		ev, err := it.Next()
		if err != nil {
			t.Fatal(err)
		}

		h.Events++

		h.HistoryBytes += proto.Size(ev)
		at := ev.GetEventTime().AsTime()
		switch ev.GetEventType() {
		case enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_STARTED:
			addPayload(ev.GetWorkflowExecutionStartedEventAttributes().GetInput())
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED:
			a := ev.GetActivityTaskScheduledEventAttributes()
			times[ev.GetEventId()] = &activityTimes{
				scheduled: at,
				measurement: baselineActivity{
					Type:       a.GetActivityType().GetName(),
					InputBytes: addPayload(a.GetInput()),
				},
			}
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_STARTED:
			a := ev.GetActivityTaskStartedEventAttributes()
			s := times[a.GetScheduledEventId()]
			s.started = at
			s.measurement.QueueMS = baselineMS(at.Sub(s.scheduled))
			s.measurement.Attempt = a.GetAttempt()
		case enumspb.EVENT_TYPE_ACTIVITY_TASK_COMPLETED:
			a := ev.GetActivityTaskCompletedEventAttributes()
			s := times[a.GetScheduledEventId()]
			s.measurement.ExecutionMS = baselineMS(at.Sub(s.started))
			s.measurement.ResultBytes = addPayload(a.GetResult())
			h.Activities = append(h.Activities, s.measurement)
		}
	}

	return h
}

type baselineLatency struct {
	Scenario  string               `json:"scenario"`
	Mode      string               `json:"mode"`
	ModelMS   int64                `json:"model_ms"`
	Latency   baselineDistribution `json:"latency"`
	Histories []baselineHistory    `json:"histories,omitempty"`
}

func TestDurableBaselineLatency(t *testing.T) {
	e := baselineEnv(t)

	var results []baselineLatency

	for _, delay := range []time.Duration{0, 200 * time.Millisecond} {
		stop := e.worker(
			t,
			durable.WorkerOptions{},
			nil,
			&durable.AgentActivities{Runs: e.runs, ModelFor: baselineModelFor(delay)},
		)

		for _, scenario := range []string{"zero", "one", "batch"} {
			for _, mode := range []string{"request", "durable"} {
				result := baselineLatency{Scenario: scenario, Mode: mode, ModelMS: delay.Milliseconds()}

				var samples []time.Duration

				for i := range 53 {
					r := e.baselineRun(t, scenario, mode == "durable")

					model, err := baselineModelFor(delay)(r.request)
					if err != nil {
						t.Fatal(err)
					}

					began := time.Now()

					if mode == "durable" {
						err = e.baselineComplete(t.Context(), r)
					} else {
						_, err = e.runs.Execute(t.Context(), r.owner, r.run.ID, r.key, r.request, model)
					}

					elapsed := time.Since(began)

					if err != nil {
						t.Fatal(err)
					}

					if got := e.status(t, r.owner, r.run.ID); got != "succeeded" {
						t.Fatalf("status=%s", got)
					}

					if i >= 3 {
						samples = append(samples, elapsed)
						if mode == "durable" {
							result.Histories = append(result.Histories, e.baselineHistory(t, r.run.ID))
						}
					}
				}

				result.Latency = baselineSummary(samples)
				results = append(results, result)
				t.Logf(
					"%s/%s model=%dms p50=%.3f p95=%.3f p99=%.3f ms",
					mode,
					scenario,
					result.ModelMS,
					result.Latency.P50,
					result.Latency.P95,
					result.Latency.P99,
				)
				baselineSave(t, "latency", results)
			}
		}

		stop()
	}
}

type baselineThroughput struct {
	Workers       int                  `json:"workers"`
	Concurrency   int                  `json:"concurrency"`
	ModelMS       int64                `json:"model_ms"`
	ElapsedMS     float64              `json:"elapsed_ms"`
	RunsPerSecond float64              `json:"runs_per_second"`
	Latency       baselineDistribution `json:"latency"`
}

func (e env) baselineParallel(t *testing.T, runs []baselineRun, concurrency int) []time.Duration {
	t.Helper()

	samples := make([]time.Duration, len(runs))
	errs := make([]error, len(runs))
	sem := make(chan struct{}, concurrency)

	var wg sync.WaitGroup

	for i, r := range runs {
		sem <- struct{}{}

		wg.Go(func() {
			defer func() { <-sem }()

			began := time.Now()
			errs[i] = e.baselineComplete(t.Context(), r)
			samples[i] = time.Since(began)
		})
	}

	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("run %s: %v", runs[i].run.ID, err)
		}
	}

	return samples
}

func TestDurableBaselineThroughput(t *testing.T) {
	e := baselineEnv(t)

	var results []baselineThroughput

	for _, delay := range []time.Duration{0, 200 * time.Millisecond} {
		for _, workers := range []int{1, 2} {
			var procs []*baselineProcess
			for range workers {
				procs = append(procs, e.baselineProcess(t.Context(), t, false, delay))
			}

			for _, concurrency := range []int{1, 8, 32} {
				// Warm each queue before starting the measured closed-loop workload.
				if err := e.baselineComplete(t.Context(), e.baselineRun(t, "one", true)); err != nil {
					t.Fatal(err)
				}

				runs := make([]baselineRun, 64)
				for i := range runs {
					runs[i] = e.baselineRun(t, "one", true)
				}

				began := time.Now()
				samples := e.baselineParallel(t, runs, concurrency)
				elapsed := time.Since(began)

				for _, r := range runs {
					if got := e.status(t, r.owner, r.run.ID); got != "succeeded" {
						t.Fatalf("status=%s", got)
					}
				}

				result := baselineThroughput{
					Workers:       workers,
					Concurrency:   concurrency,
					ModelMS:       delay.Milliseconds(),
					ElapsedMS:     baselineMS(elapsed),
					RunsPerSecond: float64(len(runs)) / elapsed.Seconds(),
					Latency:       baselineSummary(samples),
				}
				results = append(results, result)
				t.Logf(
					"workers=%d concurrency=%d model=%dms %.2f runs/s p50=%.2fms",
					workers,
					concurrency,
					result.ModelMS,
					result.RunsPerSecond,
					result.Latency.P50,
				)
				baselineSave(t, "throughput", results)
			}

			for _, proc := range procs {
				proc.stop()
			}
		}
	}
}

func TestDurableBaselineApproval(t *testing.T) {
	e := baselineEnv(t)
	backend := &tickets{keys: map[uuid.UUID]bool{}}
	e.runs.SetWriteBackend(backend)
	e.worker(
		t,
		durable.WorkerOptions{},
		nil,
		&durable.AgentActivities{
			Runs:     e.runs,
			ModelFor: func([]byte) (ai.InvocationModel, error) { return writeThenFinish{}, nil },
		},
	)

	var samples []time.Duration

	for range 50 {
		u, err := e.users.Provision(t.Context(), "approval_"+uuid.NewString())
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
		key := uuid.NewString()

		run, _, err := e.runs.Start(t.Context(), u, w.ChatID, key, agent.WriteConfig, request)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := e.runs.PrepareDurable(t.Context(), u, run.ID, key, request); err != nil {
			t.Fatal(err)
		}

		if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
			t.Fatal(err)
		}

		var pending agent.Approval

		baselinePoll(t, 30*time.Second, func() bool {
			approvals, err := e.runs.ListApprovals(t.Context(), u, run.ID)
			if err != nil {
				t.Fatal(err)
			}

			if len(approvals) != 1 {
				return false
			}

			pending = approvals[0]

			return pending.State == "pending"
		})

		began := time.Now()

		if _, err := e.runs.DecideApproval(
			t.Context(),
			u,
			run.ID,
			pending.ID,
			true,
			pending.ArgumentDigest,
		); err != nil {
			t.Fatal(err)
		}

		if err := e.client.SignalApproval(t.Context(), run.ID); err != nil {
			t.Fatal(err)
		}

		baselinePoll(t, 30*time.Second, func() bool {
			return e.count(
				t,
				`SELECT count(*) FROM agent_tool_executions WHERE run_id = $1 AND state = 'completed'`,
				run.ID,
			) == 1
		})

		samples = append(samples, time.Since(began))

		if err := e.baselineWait(t.Context(), run.ID); err != nil {
			t.Fatal(err)
		}

		if got := e.status(t, u, run.ID); got != "succeeded" {
			t.Fatalf("status=%s", got)
		}
	}

	backend.mu.Lock()
	writes := len(backend.keys)
	backend.mu.Unlock()

	if writes != 50 {
		t.Fatalf("writes=%d", writes)
	}

	result := baselineSummary(samples)
	t.Logf(
		"approval decision -> signal -> committed tool result p50=%.3f p95=%.3f p99=%.3fms",
		result.P50,
		result.P95,
		result.P99,
	)
	baselineSave(t, "approval", result)
}

func baselinePoll(t *testing.T, timeout time.Duration, ready func() bool) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()

	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal(fmt.Errorf("waiting for benchmark condition: %w", ctx.Err()))
		case <-time.After(2 * time.Millisecond):
		}
	}
}
