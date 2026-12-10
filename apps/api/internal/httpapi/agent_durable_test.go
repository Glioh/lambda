//nolint:wsl_v5 // Integration test keeps request setup and assertions together.
package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest" //nolint:depguard // Test-only PostgreSQL fixture.
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// inlineDurable runs the durable activity sequence synchronously, standing in for the Temporal
// workflow (whose real behavior internal/durable tests) so HTTP semantics can be checked alone.
type inlineDurable struct {
	runs      *agent.Service
	mu        sync.Mutex
	started   []uuid.UUID
	cancelled []uuid.UUID
}

func (d *inlineDurable) StartAgentRun(ctx context.Context, runID uuid.UUID) (string, error) {
	d.mu.Lock()
	d.started = append(d.started, runID)
	d.mu.Unlock()

	claim, err := d.runs.ClaimDurable(ctx, runID, "inline")
	if err != nil {
		return "", err
	}

	for step := int16(1); step <= claim.MaxSteps; step++ {
		out, err := d.runs.StepDurable(ctx, runID, claim.Epoch, step, agent.ScriptedModelFor)
		if err != nil || out.Terminal {
			return "inline", err
		}

		if out, err = d.runs.DispatchDurable(ctx, runID, claim.Epoch, step); err != nil || out.Terminal {
			return "inline", err
		}
	}

	return "inline", d.runs.FinishDurable(ctx, runID, "budget_exhausted", "model_invocations")
}

func (*inlineDurable) SignalApproval(context.Context, uuid.UUID) error { return nil }

func (d *inlineDurable) CancelAgentRun(_ context.Context, runID uuid.UUID) error {
	d.mu.Lock()
	d.cancelled = append(d.cancelled, runID)
	d.mu.Unlock()

	return nil
}

func TestDetachedRunIsObservableAfterReconnect(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	projects := project.NewService(pool)
	chats := chat.NewService(pool, projects, credits)
	runs := agent.NewService(pool, chats)
	durableRuns := &inlineDurable{runs: runs}
	server := NewServer(Dependencies{
		Authenticator: lifecycleAuthenticator{},
		Users:         user.NewService(pool, lifecycleDirectory{}, slog.New(slog.DiscardHandler)),
		Usage:         credits, Projects: projects, Chats: chats, AgentRuns: runs,
		AgentEngineeringUsers: []string{"alice", "bob"}, Logger: slog.New(slog.DiscardHandler),
		Durable: durableRuns,
	})
	handler, _ := server.Routes()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	do := func(method, path, who, body string, headers map[string]string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Test-User", who)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, data
	}

	var workspace ProjectWorkspace
	_, body := do(http.MethodPost, "/api/projects", "alice", `{"content":"seed"}`, nil)
	_ = json.Unmarshal(body, &workspace)
	if _, err := pool.Exec(t.Context(), `UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		workspace.ChatID); err != nil {
		t.Fatal(err)
	}

	key := map[string]string{"Idempotency-Key": "detach-1"}
	var run AgentRun
	_, body = do(http.MethodPost, "/api/agent-runs", "alice",
		`{"chatId":"`+workspace.ChatID+`","task":"detached","scenario":"batch"}`, key)
	_ = json.Unmarshal(body, &run)

	if status, _ := do(http.MethodPost, "/api/agent-runs/"+run.ID+"/detach", "alice",
		`{"task":"other task","scenario":"batch"}`, key); status != http.StatusUnprocessableEntity {
		t.Fatalf("detach with changed task status=%d", status)
	}

	if status, _ := do(http.MethodPost, "/api/agent-runs/"+run.ID+"/detach", "alice",
		`{"task":"detached","scenario":"batch"}`, key); status != http.StatusAccepted {
		t.Fatalf("detach status=%d", status)
	}

	if status, _ := do(
		http.MethodGet,
		"/api/agent-runs/"+run.ID+"/observe",
		"bob",
		"",
		nil,
	); status != http.StatusNotFound {
		t.Fatalf("foreign observe status=%d", status)
	}

	read := func(lastEventID string) (ids, types []string) {
		headers := map[string]string{}
		if lastEventID != "" {
			headers["Last-Event-ID"] = lastEventID
		}
		_, stream := do(http.MethodGet, "/api/agent-runs/"+run.ID+"/observe", "alice", "", headers)
		scanner := bufio.NewScanner(bytes.NewReader(stream))
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "id: "):
				ids = append(ids, strings.TrimPrefix(line, "id: "))
			case strings.HasPrefix(line, "event: "):
				types = append(types, strings.TrimPrefix(line, "event: "))
			}
		}
		return ids, types
	}

	ids, types := read("")
	// model, tool, tool done, tool, tool done, model, terminal.
	if strings.Join(ids, ",") != "1,2,3,4,5,6,7" || types[len(types)-1] != "agent.done.v1" {
		t.Fatalf("full replay ids=%v types=%v", ids, types)
	}

	resumed, _ := read("5")
	if strings.Join(resumed, ",") != "6,7" {
		t.Fatalf("resumed ids=%v", resumed)
	}

	if past, pastTypes := read("99"); strings.Join(past, ",") != "1,2,3,4,5,6,7" ||
		pastTypes[0] != "agent.cursor_reset.v1" {
		t.Fatalf("cursor beyond end ids=%v types=%v", past, pastTypes)
	}

	if done, _ := read("7"); len(done) != 0 {
		t.Fatalf("cursor at end ids=%v", done)
	}

	_, _ = do(http.MethodPost, "/api/agent-runs/"+run.ID+"/cancel", "alice", "", nil)
	durableRuns.mu.Lock()
	defer durableRuns.mu.Unlock()
	if len(durableRuns.started) != 1 || len(durableRuns.cancelled) != 1 {
		t.Fatalf("started=%v cancelled=%v", durableRuns.started, durableRuns.cancelled)
	}
}
