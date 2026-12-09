package test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func newAgentAPI(t *testing.T, enabled bool) (*httptest.Server, *pgxpool.Pool) {
	t.Helper()
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	projects := project.NewService(pool)
	chats := chat.NewService(pool, projects, credits)

	var allowed []string
	if enabled {
		allowed = []string{"alice", "bob"}
	}

	handler, _ := httpapi.NewServer(httpapi.Dependencies{
		Authenticator:         headerAuthenticator{},
		Users:                 user.NewService(pool, linkedDirectory{}, slog.New(slog.DiscardHandler)),
		Usage:                 credits,
		Projects:              projects,
		Chats:                 chats,
		AgentRuns:             agent.NewService(pool, chats),
		AgentEngineeringUsers: allowed,
		Logger:                slog.New(slog.DiscardHandler),
	}).Routes()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return srv, pool
}

func TestAgentEngineeringHTTPAndSSE(t *testing.T) {
	srv, pool := newAgentAPI(t, true)
	expect(
		t,
		"unauthenticated start",
		call(
			t,
			srv,
			"",
			http.MethodPost,
			"/api/agent-runs",
			map[string]string{"chatId": uuid.NewString(), "task": "exercise", "scenario": "zero"},
			nil,
		),
		401,
	)

	var workspace httpapi.ProjectWorkspace
	expect(
		t,
		"chat start",
		call(t, srv, "alice", http.MethodPost, "/api/projects", map[string]string{"content": "seed"}, &workspace),
		201,
	)

	if _, err := pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		workspace.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	expect(t, "cross-user start", callWithKey(t, srv, "bob", "foreign-chat",
		http.MethodPost, "/api/agent-runs", map[string]string{
			"chatId": workspace.ChatID, "task": "foreign", "scenario": "zero",
		}, nil), 404)

	for _, scenario := range []string{"zero", "one", "batch"} {
		body := map[string]string{"chatId": workspace.ChatID, "task": "deterministic exercise", "scenario": scenario}

		var started httpapi.AgentRun
		expect(
			t,
			"start "+scenario,
			callWithKey(t, srv, "alice", "agent-"+scenario, http.MethodPost, "/api/agent-runs", body, &started),
			201,
		)

		if started.Status != "created" {
			t.Fatalf("start status %s, want created", started.Status)
		}

		var replay httpapi.AgentRun
		expect(
			t,
			"start replay "+scenario,
			callWithKey(t, srv, "alice", "agent-"+scenario, http.MethodPost, "/api/agent-runs", body, &replay),
			201,
		)

		if replay.ID != started.ID {
			t.Fatalf("replay id=%s want %s", replay.ID, started.ID)
		}

		mismatch := map[string]string{"chatId": workspace.ChatID, "task": "different task", "scenario": scenario}
		expect(
			t,
			"idempotency mismatch",
			callWithKey(t, srv, "alice", "agent-"+scenario, http.MethodPost, "/api/agent-runs", mismatch, nil),
			422,
		)

		var hidden httpapi.AgentRun

		expect(
			t,
			"cross-user get",
			call(t, srv, "bob", http.MethodGet, "/api/agent-runs/"+started.ID, nil, nil),
			404,
		)
		expect(t, "cross-user cancel", call(t, srv, "bob", http.MethodPost,
			"/api/agent-runs/"+started.ID+"/cancel", nil, nil), 404)
		expect(t, "cross-user execute", callWithKey(t, srv, "bob", "agent-"+scenario,
			http.MethodPost, "/api/agent-runs/"+started.ID+"/events",
			map[string]string{"task": "deterministic exercise", "scenario": scenario}, nil), 404)
		expect(t, "get", call(t, srv, "alice", http.MethodGet, "/api/agent-runs/"+started.ID, nil, &hidden), 200)

		if hidden.Status != "created" {
			t.Fatalf("unexecuted state %s, want created", hidden.Status)
		}

		if hidden.Result != "" && strings.Contains(hidden.Result, "mock-alpha") {
			t.Fatal("public run leaked internal tool data")
		}

		var invalidPayload bytes.Buffer

		_ = json.NewEncoder(&invalidPayload).
			Encode(map[string]string{"task": "wrong fingerprint", "scenario": scenario})

		invalidRequest, err := http.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			srv.URL+"/api/agent-runs/"+started.ID+"/events",
			&invalidPayload,
		)
		if err != nil {
			t.Fatal(err)
		}

		invalidRequest.Header.Set("X-Test-User", "alice")
		invalidRequest.Header.Set("Idempotency-Key", "agent-"+scenario)

		invalidResponse, err := srv.Client().Do(invalidRequest)
		if err != nil {
			t.Fatal(err)
		}

		_ = invalidResponse.Body.Close()
		if invalidResponse.StatusCode != 422 ||
			strings.HasPrefix(invalidResponse.Header.Get("Content-Type"), "text/event-stream") {
			t.Fatalf(
				"fingerprint error committed stream headers: %d %s",
				invalidResponse.StatusCode,
				invalidResponse.Header.Get("Content-Type"),
			)
		}

		var payload bytes.Buffer

		_ = json.NewEncoder(&payload).Encode(map[string]string{"task": "deterministic exercise", "scenario": scenario})

		req, err := http.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			srv.URL+"/api/agent-runs/"+started.ID+"/events",
			&payload,
		)
		if err != nil {
			t.Fatal(err)
		}

		req.Header.Set("X-Test-User", "alice")
		req.Header.Set("Idempotency-Key", "agent-"+scenario)

		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}

		data, err := io.ReadAll(res.Body)
		_ = res.Body.Close()

		if err != nil {
			t.Fatal(err)
		}

		if res.StatusCode != 200 || !strings.Contains(string(data), "event: agent.state.v1") ||
			!strings.Contains(string(data), `"status":"succeeded"`) ||
			!strings.HasSuffix(string(data), "data: [DONE]\n\n") {
			t.Fatalf("scenario %s: response %d %s", scenario, res.StatusCode, data)
		}

		if len(data) > 128<<10 {
			t.Fatalf("SSE response exceeded the event budget: %d bytes", len(data))
		}

		req.Body, err = req.GetBody()
		if err != nil {
			t.Fatal(err)
		}

		replayedResponse, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}

		replayedData, err := io.ReadAll(replayedResponse.Body)
		_ = replayedResponse.Body.Close()

		if err != nil || strings.Contains(string(replayedData), `"status":"created"`) ||
			!strings.Contains(string(replayedData), `"status":"succeeded"`) {
			t.Fatalf("terminal stream replay regressed state: %s, %v", replayedData, err)
		}

		var terminal httpapi.AgentRun
		expect(t, "cancel terminal run", call(t, srv, "alice", http.MethodPost,
			"/api/agent-runs/"+started.ID+"/cancel", nil, &terminal), 200)

		if terminal.Status != "succeeded" {
			t.Fatalf("terminal cancel changed status to %s", terminal.Status)
		}
	}

	expect(
		t,
		"malformed task",
		callWithKey(
			t,
			srv,
			"alice",
			"invalid-task",
			http.MethodPost,
			"/api/agent-runs",
			map[string]string{"chatId": workspace.ChatID, "task": " ", "scenario": "zero"},
			nil,
		),
		422,
	)
}

func TestAgentEngineeringDisabledAndCancel(t *testing.T) {
	srv, _ := newAgentAPI(t, false)
	disabledBody := map[string]string{"chatId": uuid.NewString(), "task": "exercise", "scenario": "zero"}
	expect(
		t,
		"disabled route",
		call(t, srv, "alice", http.MethodPost, "/api/agent-runs", disabledBody, nil),
		404,
	)

	srv, pool := newAgentAPI(t, true)

	var workspace httpapi.ProjectWorkspace
	expect(
		t,
		"chat start",
		call(t, srv, "alice", http.MethodPost, "/api/projects", map[string]string{"content": "seed"}, &workspace),
		201,
	)

	if _, err := pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		workspace.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	body := map[string]string{"chatId": workspace.ChatID, "task": "cancel me", "scenario": "one"}

	var started httpapi.AgentRun
	expect(
		t,
		"agent start",
		callWithKey(t, srv, "alice", "agent-cancel", http.MethodPost, "/api/agent-runs", body, &started),
		201,
	)

	var cancelled httpapi.AgentRun
	expect(
		t,
		"cancel",
		call(t, srv, "alice", http.MethodPost, "/api/agent-runs/"+started.ID+"/cancel", nil, &cancelled),
		200,
	)

	if cancelled.Status != "cancelled" {
		t.Fatalf("cancel status %s", cancelled.Status)
	}

	var replay httpapi.AgentRun
	expect(
		t,
		"cancel replay",
		call(t, srv, "alice", http.MethodPost, "/api/agent-runs/"+started.ID+"/cancel", nil, &replay),
		200,
	)

	if replay.Status != "cancelled" {
		t.Fatalf("cancel replay status %s", replay.Status)
	}
}
