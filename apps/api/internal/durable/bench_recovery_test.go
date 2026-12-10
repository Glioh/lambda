package durable_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

// Re-executed only by the benchmark parent, so abrupt worker loss kills a real process.
func TestDurableBaselineWorker(t *testing.T) {
	if os.Getenv("DURABLE_BENCH_CHILD") != "1" {
		t.Skip("benchmark worker subprocess")
	}

	pool, err := pgxpool.New(t.Context(), os.Getenv("DURABLE_BENCH_DATABASE"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	runs := agent.NewService(pool, chat.NewService(pool, project.NewService(pool), usage.NewService(pool)))
	cfg := config.Temporal{
		Address:         os.Getenv("TEST_TEMPORAL_ADDRESS"),
		Namespace:       os.Getenv("TEST_TEMPORAL_NAMESPACE"),
		TaskQueuePrefix: os.Getenv("DURABLE_BENCH_QUEUE"),
	}

	c, err := durable.Dial(t.Context(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	stdinDone := make(chan struct{})

	go func() { _, _ = io.Copy(io.Discard, os.Stdin); cancel(); close(stdinDone) }()

	delay, err := time.ParseDuration(os.Getenv("DURABLE_BENCH_DELAY"))
	if err != nil {
		t.Fatal(err)
	}

	modelFor := baselineModelFor(delay)
	if os.Getenv("DURABLE_BENCH_BLOCK") == "1" {
		modelFor = func([]byte) (ai.InvocationModel, error) { return baselineHangingModel{}, nil }
	}

	if err := c.RunWorkers(
		ctx,
		durable.WorkerOptions{StopTimeout: 100 * time.Millisecond},
		nil,
		&durable.AgentActivities{Runs: runs, ModelFor: modelFor},
	); err != nil {
		t.Fatal(err)
	}

	<-stdinDone
}

type baselineHangingModel struct{}

func (baselineHangingModel) Invoke(ctx context.Context, _ ai.InvocationRequest) (ai.InvocationResult, error) {
	<-ctx.Done()
	return ai.InvocationResult{}, ctx.Err()
}

type baselineBuffer struct {
	mu    sync.Mutex
	bytes bytes.Buffer
}

func (b *baselineBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.bytes.Write(p)
}

func (b *baselineBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.bytes.String() }

type baselineProcess struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	done     chan struct{}
	killOnce sync.Once
	output   *baselineBuffer
}

func (e env) baselineProcess(ctx context.Context, t *testing.T, block bool, delay time.Duration) *baselineProcess {
	t.Helper()
	//nolint:gosec // Fixed selector re-executes the current test binary, with no external program.
	cmd := exec.CommandContext(
		ctx,
		os.Args[0],
		"-test.run=^TestDurableBaselineWorker$",
		"-test.count=1",
		"-test.timeout=20m",
	)

	blockValue := "0"
	if block {
		blockValue = "1"
	}

	cmd.Env = append(
		os.Environ(),
		"DURABLE_BENCH_CHILD=1",
		"DURABLE_BENCH_DATABASE="+e.pool.Config().ConnString(),
		"DURABLE_BENCH_QUEUE="+e.cfg.TaskQueuePrefix,
		"TEST_TEMPORAL_NAMESPACE="+e.cfg.Namespace,
		"DURABLE_BENCH_BLOCK="+blockValue,
		"DURABLE_BENCH_DELAY="+delay.String(),
	)
	out := &baselineBuffer{}
	cmd.Stdout, cmd.Stderr = out, out

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	p := &baselineProcess{cmd: cmd, stdin: stdin, done: make(chan struct{}), output: out}
	go func() { _ = cmd.Wait(); close(p.done) }()

	t.Cleanup(func() {
		p.kill()

		if t.Failed() {
			t.Logf("worker process output: %s", out.String())
		}
	})

	return p
}

func (p *baselineProcess) kill() {
	p.killOnce.Do(func() {
		select {
		case <-p.done:
			return
		default:
		}

		_ = p.cmd.Process.Kill()
		<-p.done
		_ = p.stdin.Close()
	})
}

func (p *baselineProcess) stop() {
	_ = p.stdin.Close()
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		p.kill()
	}
}

type baselineFailover struct {
	Mode           string               `json:"mode"`
	StopToComplete baselineDistribution `json:"stop_to_complete"`
}

func TestDurableBaselineFailover(t *testing.T) {
	e := baselineEnv(t)

	var results []baselineFailover

	for _, mode := range []string{"graceful", "process_kill"} {
		var samples []time.Duration

		for range 3 {
			r := e.baselineRun(t, "zero", true)
			first := e.baselineProcess(t.Context(), t, true, 200*time.Millisecond)
			if _, err := e.client.StartAgentRun(t.Context(), r.run.ID); err != nil {
				t.Fatal(err)
			}

			baselinePoll(t, 30*time.Second, func() bool {
				return e.count(
					t,
					`SELECT count(*) FROM agent_durable_attempts WHERE run_id = $1 AND state = 'started'`,
					r.run.ID,
				) == 1
			})
			second := e.baselineProcess(t.Context(), t, false, 200*time.Millisecond)
			began := time.Now()

			if mode == "graceful" {
				first.stop()
			} else {
				first.kill()
			}

			if err := e.baselineWait(t.Context(), r.run.ID); err != nil {
				t.Fatal(err)
			}

			samples = append(samples, time.Since(began))

			if got := e.status(t, r.owner, r.run.ID); got != "succeeded" {
				t.Fatalf("status=%s", got)
			}

			if n := e.count(
				t,
				`SELECT count(*) FROM messages WHERE chat_id=$1 AND role='assistant'`,
				r.run.ChatID,
			); n != 1 {
				t.Fatalf("assistant publications=%d", n)
			}

			if n := e.count(
				t,
				`SELECT count(*) FROM agent_durable_attempts WHERE run_id=$1 AND state='unknown'`,
				r.run.ID,
			); n != 1 {
				t.Fatalf("unknown attempts=%d", n)
			}

			second.stop()
		}

		result := baselineFailover{Mode: mode, StopToComplete: baselineSummary(samples)}
		results = append(results, result)
		t.Logf(
			"%s stop -> complete p50=%.3f p95=%.3f p99=%.3fms",
			mode,
			result.StopToComplete.P50,
			result.StopToComplete.P95,
			result.StopToComplete.P99,
		)
		baselineSave(t, "failover", results)
	}
}

type baselineSoak struct {
	Seed                    uint64               `json:"seed"`
	Runs                    int                  `json:"runs"`
	Concurrency             int                  `json:"concurrency"`
	Restarts                []string             `json:"restarts"`
	Outcomes                map[string]int       `json:"outcomes"`
	UnknownAttempts         int                  `json:"unknown_attempts"`
	MaxUnknownPerStep       int                  `json:"max_unknown_per_step"`
	DuplicateCompletedCalls int                  `json:"duplicate_completed_calls"`
	ElapsedMS               float64              `json:"elapsed_ms"`
	Latency                 baselineDistribution `json:"latency"`
	RunIDs                  []string             `json:"run_ids"`
}

// The requested one-unknown bound is checked by the soak. This separate adversarial probe
// captures the owner's existing two-lost-attempt contract without hiding its difference.
func TestDurableBaselineRepeatedLoss(t *testing.T) {
	e := baselineEnv(t)
	r := e.baselineRun(t, "zero", true)
	if _, err := e.client.StartAgentRun(t.Context(), r.run.ID); err != nil {
		t.Fatal(err)
	}

	for attempt := 1; attempt <= 2; attempt++ {
		worker := e.baselineProcess(t.Context(), t, true, 0)
		baselinePoll(t, 30*time.Second, func() bool {
			return e.count(t, `SELECT count(*) FROM agent_durable_attempts WHERE run_id=$1`, r.run.ID) == attempt
		})
		worker.stop()
	}

	last := e.baselineProcess(t.Context(), t, false, 0)
	if err := e.baselineWait(t.Context(), r.run.ID); err != nil {
		t.Fatal(err)
	}

	last.stop()

	status := e.status(t, r.owner, r.run.ID)
	unknown := e.count(t, `SELECT count(*) FROM agent_durable_attempts WHERE run_id=$1 AND state='unknown'`, r.run.ID)
	baselineSave(
		t,
		"repeated-loss",
		map[string]any{"run_id": r.run.ID, "status": status, "unknown_attempts_in_step_1": unknown},
	)

	if status != "incomplete" || unknown != 2 {
		t.Fatalf("repeated loss status=%s unknown attempts=%d; owner contract changed", status, unknown)
	}

	t.Log("requirement gap: two consecutive worker losses leave two unknown attempts in step 1 and an incomplete run")
}

func TestDurableBaselineSoak(t *testing.T) {
	e := baselineEnv(t)
	res := baselineSoak{Seed: 118, Runs: 200, Concurrency: 8, Outcomes: map[string]int{}}
	//nolint:gosec // Repeatable fault schedule and scenario mix, not security-sensitive randomness.
	rng := rand.New(rand.NewPCG(res.Seed, 17))
	runs := make([]baselineRun, res.Runs)

	scenarios := []string{"zero", "one", "batch"}
	wantTools := make([]int, len(runs))
	for i := range runs {
		scenario := rng.IntN(len(scenarios))
		wantTools[i] = scenario
		runs[i] = e.baselineRun(t, scenarios[scenario], true)
		res.RunIDs = append(res.RunIDs, runs[i].run.ID.String())
	}

	workers := []*baselineProcess{
		e.baselineProcess(t.Context(), t, false, 200*time.Millisecond),
		e.baselineProcess(t.Context(), t, false, 200*time.Millisecond),
	}

	chaosCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)

		for range 8 {
			select {
			case <-chaosCtx.Done():
				return
			case <-time.After(1500*time.Millisecond + time.Duration(rng.IntN(1500))*time.Millisecond):
			}

			slot := rng.IntN(2)
			if rng.IntN(2) == 0 {
				workers[slot].kill()

				res.Restarts = append(res.Restarts, "process_kill")
			} else {
				workers[slot].stop()

				res.Restarts = append(res.Restarts, "graceful")
			}

			workers[slot] = e.baselineProcess(context.WithoutCancel(chaosCtx), t, false, 200*time.Millisecond)
		}
	}()

	start := time.Now()
	samples := e.baselineParallel(t, runs, res.Concurrency)
	res.ElapsedMS = baselineMS(time.Since(start))

	cancel()
	<-done

	for _, worker := range workers {
		worker.stop()
	}

	res.Latency = baselineSummary(samples)

	for i, r := range runs {
		var status, reason string
		if err := e.pool.QueryRow(t.Context(), `SELECT status,coalesce(terminal_result->>'reason','') FROM agent_runs WHERE id=$1`, r.run.ID).
			Scan(&status, &reason); err != nil {
			t.Fatal(err)
		}

		res.Outcomes[status+"/"+reason]++
		if status == "running" {
			t.Errorf("run %s not terminal", r.run.ID)
		}

		if status == "succeeded" {
			if n := e.count(
				t,
				`SELECT count(*) FROM messages WHERE chat_id=$1 AND role='assistant'`,
				r.run.ChatID,
			); n != 1 {
				t.Errorf("run %s publications=%d", r.run.ID, n)
			}

			if n := e.count(
				t,
				`SELECT count(*) FROM agent_tool_executions WHERE run_id=$1 AND state='completed'`,
				r.run.ID,
			); n != wantTools[i] {
				t.Errorf("run %s completed tools=%d want=%d", r.run.ID, n, wantTools[i])
			}
		}
	}

	res.DuplicateCompletedCalls = e.count(
		t,
		`SELECT count(*) FROM (SELECT 1 FROM agent_tool_executions WHERE run_id=ANY($1::uuid[]) AND state='completed' GROUP BY run_id,invocation_id,provider_call_id HAVING count(*)>1) d`,
		res.RunIDs,
	)
	res.UnknownAttempts = e.count(
		t,
		`SELECT count(*) FROM agent_durable_attempts WHERE run_id=ANY($1::uuid[]) AND state='unknown'`,
		res.RunIDs,
	)
	res.MaxUnknownPerStep = e.count(
		t,
		`SELECT coalesce(max(n),0)::int FROM (SELECT count(*) n FROM agent_durable_attempts WHERE run_id=ANY($1::uuid[]) AND state='unknown' GROUP BY run_id,step_number) u`,
		res.RunIDs,
	)
	baselineSave(t, "soak", res)
	t.Logf(
		"soak runs=%d elapsed=%.2fs outcomes=%v restarts=%v unknown=%d max unknown/step=%d",
		res.Runs,
		res.ElapsedMS/1000,
		res.Outcomes,
		res.Restarts,
		res.UnknownAttempts,
		res.MaxUnknownPerStep,
	)

	if len(res.Restarts) == 0 {
		t.Error("no worker restarted")
	}

	if res.DuplicateCompletedCalls != 0 {
		t.Errorf("duplicated completed tool executions=%d", res.DuplicateCompletedCalls)
	}

	if res.MaxUnknownPerStep > 1 {
		t.Errorf("unknown attempts per step=%d; required <=1", res.MaxUnknownPerStep)
	}
}
