package durable_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

type mixedResource struct {
	At          time.Time `json:"at"`
	PID         int       `json:"pid"`
	Goroutines  int       `json:"goroutines"`
	Heap        uint64    `json:"live_heap_bytes"`
	Connections int32     `json:"pool_connections"`
}

// A forced GC makes live-heap samples comparable; its pause is included in workload timing.
func mixedResourceNow(pool *pgxpool.Pool) mixedResource {
	runtime.GC()

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	return mixedResource{time.Now().UTC(), os.Getpid(), runtime.NumGoroutine(), mem.HeapAlloc, pool.Stat().TotalConns()}
}

type mixedBackend struct{ url string }

func (b mixedBackend) Write(ctx context.Context, key, _ uuid.UUID, _ json.RawMessage) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url+"/"+key.String(), nil)
	if err != nil {
		return nil, err
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}

	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mock write status %d", res.StatusCode)
	}

	return io.ReadAll(res.Body)
}

func mixedModelFor(request []byte) (ai.InvocationModel, error) {
	var task struct {
		Scenario string `json:"scenario"`
	}
	if err := json.Unmarshal(request, &task); err != nil {
		return nil, err
	}

	if task.Scenario == "" {
		return baselineModel{inner: writeThenFinish{}, delay: 200 * time.Millisecond}, nil
	}

	return baselineModelFor(200 * time.Millisecond)(request)
}

// Same re-executed-test-binary pattern as bench_recovery_test.go; never kills shared services.
func TestMixedSoakWorker(t *testing.T) {
	if os.Getenv("MIXED_SOAK_CHILD") != "1" {
		t.Skip("mixed-soak subprocess only")
	}

	pool, err := pgxpool.New(t.Context(), os.Getenv("DURABLE_BENCH_DATABASE"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	runs := agent.NewService(pool, chat.NewService(pool, project.NewService(pool), usage.NewService(pool)))
	runs.SetWriteBackend(mixedBackend{os.Getenv("MIXED_SOAK_BACKEND")})

	c, err := durable.Dial(t.Context(), config.Temporal{
		Address: os.Getenv(
			"TEST_TEMPORAL_ADDRESS",
		),
		Namespace:       os.Getenv("TEST_TEMPORAL_NAMESPACE"),
		TaskQueuePrefix: os.Getenv("DURABLE_BENCH_QUEUE"),
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	stdinDone := make(chan struct{})

	go func() { _, _ = io.Copy(io.Discard, os.Stdin); cancel(); close(stdinDone) }()

	metrics := mixedFile(t, os.Getenv("MIXED_SOAK_METRICS"))
	defer func() { _ = metrics.Close() }()

	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)

		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()

		for {
			if err := json.NewEncoder(metrics).Encode(mixedResourceNow(pool)); err != nil {
				t.Error(err)
				return
			}

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	if err := c.RunWorkers(
		ctx,
		durable.WorkerOptions{StopTimeout: 100 * time.Millisecond},
		nil,
		&durable.AgentActivities{Runs: runs, ModelFor: mixedModelFor},
	); err != nil {
		t.Error(err)
	}

	cancel()
	<-monitorDone
	<-stdinDone
}

func mixedFile(t *testing.T, path string) *os.File {
	t.Helper()
	//nolint:gosec // Operator-selected local raw evidence destination.
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}

	return f
}

func (e env) mixedProcess(ctx context.Context, t *testing.T, backend, metrics string) *baselineProcess {
	t.Helper()
	//nolint:gosec // Re-execute only this test binary with a fixed selector.
	cmd := exec.CommandContext(
		ctx,
		os.Args[0],
		"-test.run=^TestMixedSoakWorker$",
		"-test.count=1",
		"-test.timeout=45m",
	)

	cmd.Env = append(
		os.Environ(),
		"MIXED_SOAK_CHILD=1",
		"DURABLE_BENCH_DATABASE="+e.pool.Config().ConnString(),
		"DURABLE_BENCH_QUEUE="+e.cfg.TaskQueuePrefix,
		"TEST_TEMPORAL_NAMESPACE="+e.cfg.Namespace,
		"MIXED_SOAK_BACKEND="+backend,
		"MIXED_SOAK_METRICS="+metrics,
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
		//nolint:gosec // The fixed log filename is inside the operator's evidence directory.
		if err := os.WriteFile(
			filepath.Join(filepath.Dir(metrics), fmt.Sprintf("worker-%d.log", cmd.Process.Pid)),
			[]byte(out.String()),
			0o600,
		); err != nil {
			t.Error(err)
		}
	})

	return p
}

type mixedLedger struct {
	mu    sync.Mutex
	calls map[string]int
}

func (l *mixedLedger) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	if _, err := uuid.Parse(r.URL.Path[1:]); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	l.mu.Lock()
	l.calls[r.URL.Path[1:]]++
	l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"id":"mock-ticket"}`)
}
