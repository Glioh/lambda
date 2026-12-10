package durable_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/durable"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
)

// faultProxy forwards TCP to a target until Cut, which drops every connection and refuses new ones
// until Restore. It injects an outage of one dependency without touching shared containers.
type faultProxy struct {
	target   string
	listener net.Listener
	mu       sync.Mutex
	down     bool
	conns    map[net.Conn]struct{}
	wg       sync.WaitGroup
}

func newFaultProxy(t *testing.T, target string) *faultProxy {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	p := &faultProxy{target: target, listener: l, conns: map[net.Conn]struct{}{}}

	p.wg.Go(p.accept)

	t.Cleanup(func() {
		_ = l.Close()

		p.Cut()
		p.wg.Wait()
	})

	return p
}

func (p *faultProxy) addr() string { return p.listener.Addr().String() }

func (p *faultProxy) accept() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}

		p.mu.Lock()
		if p.down {
			p.mu.Unlock()

			_ = client.Close()

			continue
		}

		p.conns[client] = struct{}{}
		p.mu.Unlock()

		p.wg.Go(func() { p.pipe(client) })
	}
}

func (p *faultProxy) pipe(client net.Conn) {
	defer p.forget(client)

	server, err := net.DialTimeout("tcp", p.target, 5*time.Second)
	if err != nil {
		return
	}

	p.mu.Lock()
	if p.down {
		p.mu.Unlock()

		_ = server.Close()

		return
	}

	p.conns[server] = struct{}{}
	p.mu.Unlock()

	defer p.forget(server)

	done := make(chan struct{}, 2)

	go func() { _, _ = io.Copy(server, client); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, server); done <- struct{}{} }()

	<-done

	_ = client.Close()
	_ = server.Close()

	<-done
}

func (p *faultProxy) forget(c net.Conn) {
	_ = c.Close()

	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()
}

// Cut drops all live connections and refuses new ones.
func (p *faultProxy) Cut() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.down = true
	for c := range p.conns {
		_ = c.Close()
	}
}

// Restore accepts connections again.
func (p *faultProxy) Restore() {
	p.mu.Lock()
	p.down = false
	p.mu.Unlock()
}

// proxiedOwners rebuilds the owner services on a pool that reaches the test database through a
// fault proxy, so the workers' PostgreSQL can fail while the test's own pool keeps observing.
func (e env) proxiedOwners(t *testing.T) (*agent.Service, *faultProxy) {
	t.Helper()

	cfg := e.pool.Config().Copy()
	proxy := newFaultProxy(t, net.JoinHostPort(cfg.ConnConfig.Host, strconv.Itoa(int(cfg.ConnConfig.Port))))

	host, port, _ := net.SplitHostPort(proxy.addr())
	n, _ := strconv.ParseUint(port, 10, 16)
	cfg.ConnConfig.Host, cfg.ConnConfig.Port = host, uint16(n)
	cfg.ConnConfig.ConnectTimeout = 2 * time.Second

	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(pool.Close)

	projects, credits := project.NewService(pool), usage.NewService(pool)

	return agent.NewService(pool, chat.NewService(pool, projects, credits)), proxy
}

// A PostgreSQL outage while a durable step's model call is in flight: the result cannot be
// recorded, the activity retries after the database returns, and the run converges to one
// publication without being recorded as a terminal failure.
func TestPostgresOutageDuringStepRetriesInsteadOfFailing(t *testing.T) {
	e := newEnv(t)
	u, run := e.prepared(t, "task", "zero")
	runs, proxy := e.proxiedOwners(t)

	var calls atomic.Int32

	entered := make(chan struct{})
	release := make(chan struct{})
	model := modelFunc(func(ctx context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
		if calls.Add(1) == 1 {
			close(entered)

			select {
			case <-release:
			case <-ctx.Done():
				return ai.InvocationResult{}, ctx.Err()
			}
		}

		return ai.InvocationResult{
			InvocationID: r.InvocationID, AttemptID: r.AttemptID, Stop: ai.StopFinal,
			Content: []ai.ContentBlock{{Text: "answer"}}, Usage: ai.Usage{Certainty: ai.UsageFinal},
		}, nil
	})

	e.worker(t, durable.WorkerOptions{}, nil, &durable.AgentActivities{
		Runs: runs, ModelFor: func([]byte) (ai.InvocationModel, error) { return model, nil },
	})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	<-entered
	proxy.Cut()
	close(release)

	time.Sleep(3 * time.Second)

	if got := e.status(t, u, run.ID); got != "running" {
		t.Fatalf("outage recorded a terminal outcome: %s", got)
	}

	proxy.Restore()
	e.wait(t, run.ID)

	if got := e.status(t, u, run.ID); got != "succeeded" {
		t.Fatalf("status after recovery=%s", got)
	}

	if n := e.count(t, `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, run.ChatID); n != 1 {
		t.Fatalf("assistant messages=%d", n)
	}

	if calls.Load() > 2 {
		t.Fatalf("model calls=%d", calls.Load())
	}
}

// A Temporal frontend outage while a step runs: the worker cannot report completion or poll. Once
// the frontend is reachable again the run converges: a lost completion is retried after the
// heartbeat timeout and replays the committed result.
func TestTemporalOutageDuringStepConverges(t *testing.T) {
	e := newEnv(t)
	u, run := e.prepared(t, "task", "zero")
	proxy := newFaultProxy(t, e.cfg.Address)

	cfg := e.cfg
	cfg.Address = proxy.addr()

	proxied, err := durable.Dial(t.Context(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(proxied.Close)

	var calls atomic.Int32

	entered := make(chan struct{})
	release := make(chan struct{})
	model := modelFunc(func(ctx context.Context, r ai.InvocationRequest) (ai.InvocationResult, error) {
		if calls.Add(1) == 1 {
			close(entered)

			select {
			case <-release:
			case <-ctx.Done():
				return ai.InvocationResult{}, ctx.Err()
			}
		}

		return ai.InvocationResult{
			InvocationID: r.InvocationID, AttemptID: r.AttemptID, Stop: ai.StopFinal,
			Content: []ai.ContentBlock{{Text: "answer"}}, Usage: ai.Usage{Certainty: ai.UsageFinal},
		}, nil
	})

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)

	go func() {
		done <- proxied.RunWorkers(ctx, durable.WorkerOptions{}, nil, &durable.AgentActivities{
			Runs: e.runs, ModelFor: func([]byte) (ai.InvocationModel, error) { return model, nil },
		})
	}()

	t.Cleanup(func() {
		cancel()

		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})

	if _, err := e.client.StartAgentRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}

	<-entered
	proxy.Cut()
	close(release)

	// The step commits in PostgreSQL while Temporal is unreachable.
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if e.status(t, u, run.ID) == "succeeded" {
			break
		}
	}

	time.Sleep(2 * time.Second)
	proxy.Restore()

	waitCtx, waitCancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer waitCancel()

	if err := e.raw.GetWorkflow(waitCtx, "agent-run/"+run.ID.String(), "").Get(waitCtx, nil); err != nil {
		t.Fatalf("workflow after outage: %v", err)
	}

	if got := e.status(t, u, run.ID); got != "succeeded" || calls.Load() != 1 {
		t.Fatalf("status=%s model calls=%d", got, calls.Load())
	}

	if n := e.count(t, `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, run.ChatID); n != 1 {
		t.Fatalf("assistant messages=%d", n)
	}
}
