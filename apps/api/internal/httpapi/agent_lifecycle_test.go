//nolint:wsl_v5 // These integration tests keep lifecycle setup and assertions together.
package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest" //nolint:depguard // Test-only PostgreSQL fixture.
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type lifecycleAuthenticator struct{}

func (lifecycleAuthenticator) Authenticate(r *http.Request) (auth.Principal, error) {
	if id := r.Header.Get("X-Test-User"); id != "" {
		return auth.Principal{WorkOSUserID: id}, nil
	}
	return auth.Principal{}, auth.ErrUnauthenticated
}

type lifecycleDirectory struct{}

func (lifecycleDirectory) LinkExternalID(context.Context, string, uuid.UUID) error { return nil }

type blockingAgentModel struct {
	entered   chan struct{}
	cancelled chan struct{}
}

func (m blockingAgentModel) Invoke(ctx context.Context, req ai.InvocationRequest) (ai.InvocationResult, error) {
	close(m.entered)
	<-ctx.Done()
	close(m.cancelled)
	return ai.InvocationResult{
		InvocationID: req.InvocationID,
		AttemptID:    req.AttemptID,
		Stop:         ai.StopCancelled,
		Cancelled:    true,
		Usage:        ai.Usage{Certainty: ai.UsageUnknown},
		Err:          ctx.Err(),
	}, ctx.Err()
}

func TestAgentOwnerDisconnectCancelsExecutionButObserverDisconnectDoesNot(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	projects := project.NewService(pool)
	chats := chat.NewService(pool, projects, credits)
	model := blockingAgentModel{entered: make(chan struct{}), cancelled: make(chan struct{})}
	server := NewServer(Dependencies{
		Authenticator:         lifecycleAuthenticator{},
		Users:                 user.NewService(pool, lifecycleDirectory{}, slog.New(slog.DiscardHandler)),
		Usage:                 credits,
		Projects:              projects,
		Chats:                 chats,
		AgentRuns:             agent.NewService(pool, chats),
		AgentEngineeringUsers: []string{"alice", "bob"},
		Logger:                slog.New(slog.DiscardHandler),
	})
	server.agentModel = func(string) ai.InvocationModel { return model }
	handler, _ := server.Routes()
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)

	projectRequest, _ := http.NewRequest(
		http.MethodPost,
		httpServer.URL+"/api/projects",
		strings.NewReader(`{"content":"seed"}`),
	)
	projectRequest.Header.Set("Content-Type", "application/json")
	projectRequest.Header.Set("X-Test-User", "alice")
	projectResponse, err := httpServer.Client().Do(projectRequest)
	if err != nil {
		t.Fatal(err)
	}
	var workspace ProjectWorkspace
	if err := json.NewDecoder(projectResponse.Body).Decode(&workspace); err != nil {
		t.Fatal(err)
	}
	_ = projectResponse.Body.Close()
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		workspace.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	startRequest, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/api/agent-runs", strings.NewReader(
		`{"chatId":"`+workspace.ChatID+`","task":"hold execution","scenario":"zero"}`,
	))
	startRequest.Header.Set("Content-Type", "application/json")
	startRequest.Header.Set("X-Test-User", "alice")
	startRequest.Header.Set("Idempotency-Key", "owner-disconnect")
	startResponse, err := httpServer.Client().Do(startRequest)
	if err != nil {
		t.Fatal(err)
	}
	var run AgentRun
	if err := json.NewDecoder(startResponse.Body).Decode(&run); err != nil {
		t.Fatal(err)
	}
	_ = startResponse.Body.Close()

	payload := `{"task":"hold execution","scenario":"zero"}`
	ownerRequest, _ := http.NewRequest(
		http.MethodPost,
		httpServer.URL+"/api/agent-runs/"+run.ID+"/events",
		strings.NewReader(payload),
	)
	ownerRequest.Header.Set("Content-Type", "application/json")
	ownerRequest.Header.Set("X-Test-User", "alice")
	ownerRequest.Header.Set("Idempotency-Key", "owner-disconnect")
	var ownerConn net.Conn
	ownerRequest = ownerRequest.WithContext(httptrace.WithClientTrace(ownerRequest.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { ownerConn = info.Conn },
	}))
	ownerResponse, err := httpServer.Client().Do(ownerRequest)
	if err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(ownerResponse.Body).
		ReadString('\n'); err != nil ||
		line != "event: agent.state.v1\n" {
		t.Fatalf("owner stream did not start: %q, %v", line, err)
	}
	select {
	case <-model.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("execution did not enter its model invocation")
	}

	var claimed bool
	if err := pool.QueryRow(t.Context(), `SELECT execution_claimed FROM agent_runs WHERE id = $1`, run.ID).
		Scan(&claimed); err != nil ||
		!claimed {
		t.Fatalf("execution was not claimed before disconnect: claimed=%v err=%v", claimed, err)
	}

	observerRequest, _ := http.NewRequest(
		http.MethodPost,
		httpServer.URL+"/api/agent-runs/"+run.ID+"/events",
		strings.NewReader(payload),
	)
	observerRequest.Header.Set("Content-Type", "application/json")
	observerRequest.Header.Set("X-Test-User", "alice")
	observerRequest.Header.Set("Idempotency-Key", "owner-disconnect")
	observerResponse, err := httpServer.Client().Do(observerRequest)
	if err != nil {
		t.Fatal(err)
	}
	observerLine, err := bufio.NewReader(observerResponse.Body).ReadString('\n')
	_ = observerResponse.Body.Close()
	if err != nil || observerLine != "event: agent.state.v1\n" {
		t.Fatalf("observer stream did not start: %q, %v", observerLine, err)
	}
	select {
	case <-model.cancelled:
		t.Fatal("observer disconnect cancelled the owner's model")
	default:
	}

	_ = ownerResponse.Body.Close()
	if ownerConn != nil {
		_ = ownerConn.Close()
	}
	select {
	case <-model.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("owner disconnect did not cancel the model")
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var status string
		if err := pool.QueryRow(t.Context(), `SELECT status FROM agent_runs WHERE id = $1`, run.ID).
			Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status == "cancelled" || status == "incomplete" {
			var attempts, assistantMessages int
			if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_attempts WHERE run_id = $1`, run.ID).
				Scan(&attempts); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, workspace.ChatID).
				Scan(&assistantMessages); err != nil {
				t.Fatal(err)
			}
			if attempts != 1 || assistantMessages != 0 {
				t.Fatalf(
					"disconnect outcome status=%s attempts=%d assistantMessages=%d",
					status,
					attempts,
					assistantMessages,
				)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}

	var status string
	if err := pool.QueryRow(t.Context(), `SELECT status FROM agent_runs WHERE id = $1`, run.ID).
		Scan(&status); err != nil {
		t.Fatal(err)
	}
	t.Fatalf("execution did not persist cancellation: %s", status)
}

func TestServeShutdownCancelsAndJoinsAgentExecution(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	projects := project.NewService(pool)
	chats := chat.NewService(pool, projects, credits)
	model := blockingAgentModel{entered: make(chan struct{}), cancelled: make(chan struct{})}
	server := NewServer(Dependencies{
		Authenticator:         lifecycleAuthenticator{},
		Users:                 user.NewService(pool, lifecycleDirectory{}, slog.New(slog.DiscardHandler)),
		Usage:                 credits,
		Projects:              projects,
		Chats:                 chats,
		AgentRuns:             agent.NewService(pool, chats),
		AgentEngineeringUsers: []string{"alice"},
		Logger:                slog.New(slog.DiscardHandler),
	})
	server.agentModel = func(string) ai.InvocationModel { return model }
	handler, _ := server.Routes()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, cancel := context.WithCancel(t.Context())
	serveDone := make(chan error, 1)
	serveFinished := false
	go func() { serveDone <- Serve(serveCtx, listener, handler, slog.New(slog.DiscardHandler)) }()
	defer func() {
		cancel()
		if !serveFinished {
			select {
			case err := <-serveDone:
				_ = err
			case <-time.After(2 * shutdownTimeout):
				t.Error("Serve did not join after cleanup")
			}
		}
	}()
	baseURL := "http://" + listener.Addr().String()
	client := &http.Client{Timeout: 5 * time.Second}

	projectRequest, _ := http.NewRequest(
		http.MethodPost,
		baseURL+"/api/projects",
		strings.NewReader(`{"content":"seed"}`),
	)
	projectRequest.Header.Set("Content-Type", "application/json")
	projectRequest.Header.Set("X-Test-User", "alice")
	projectResponse, err := client.Do(projectRequest)
	if err != nil {
		t.Fatal(err)
	}
	var workspace ProjectWorkspace
	if err := json.NewDecoder(projectResponse.Body).Decode(&workspace); err != nil {
		t.Fatal(err)
	}
	_ = projectResponse.Body.Close()
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		workspace.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	startRequest, _ := http.NewRequest(http.MethodPost, baseURL+"/api/agent-runs", strings.NewReader(
		`{"chatId":"`+workspace.ChatID+`","task":"shutdown me","scenario":"zero"}`,
	))
	startRequest.Header.Set("Content-Type", "application/json")
	startRequest.Header.Set("X-Test-User", "alice")
	startRequest.Header.Set("Idempotency-Key", "shutdown-run")
	startResponse, err := client.Do(startRequest)
	if err != nil {
		t.Fatal(err)
	}
	var run AgentRun
	if err := json.NewDecoder(startResponse.Body).Decode(&run); err != nil {
		t.Fatal(err)
	}
	_ = startResponse.Body.Close()

	request, _ := http.NewRequest(http.MethodPost, baseURL+"/api/agent-runs/"+run.ID+"/events", strings.NewReader(
		`{"task":"shutdown me","scenario":"zero"}`,
	))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Test-User", "alice")
	request.Header.Set("Idempotency-Key", "shutdown-run")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(response.Body).ReadString('\n'); err != nil || line != "event: agent.state.v1\n" {
		t.Fatalf("execution stream did not start: %q, %v", line, err)
	}
	select {
	case <-model.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("execution did not enter its model invocation")
	}
	cancel()

	select {
	case <-model.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve shutdown did not cancel the model")
	}
	select {
	case err := <-serveDone:
		serveFinished = true
		if err != nil {
			t.Fatalf("Serve shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not join the cancelled request")
	}
	_ = response.Body.Close()

	var status string
	if err := pool.QueryRow(t.Context(), `SELECT status FROM agent_runs WHERE id = $1`, run.ID).
		Scan(&status); err != nil {
		t.Fatal(err)
	}
	var attempts, assistantMessages int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_attempts WHERE run_id = $1`, run.ID).
		Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, workspace.ChatID).
		Scan(&assistantMessages); err != nil {
		t.Fatal(err)
	}
	if status != "cancelled" && status != "incomplete" || attempts != 1 || assistantMessages != 0 {
		t.Fatalf("shutdown outcome status=%s attempts=%d assistantMessages=%d", status, attempts, assistantMessages)
	}
}

func TestAgentPostHeaderPersistenceErrorIsSanitizedAndUnconfirmed(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	projects := project.NewService(pool)
	chats := chat.NewService(pool, projects, credits)
	server := NewServer(Dependencies{
		Authenticator:         lifecycleAuthenticator{},
		Users:                 user.NewService(pool, lifecycleDirectory{}, slog.New(slog.DiscardHandler)),
		Usage:                 credits,
		Projects:              projects,
		Chats:                 chats,
		AgentRuns:             agent.NewService(pool, chats),
		AgentEngineeringUsers: []string{"alice"},
		Logger:                slog.New(slog.DiscardHandler),
	})
	handler, _ := server.Routes()
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)

	projectRequest, _ := http.NewRequest(
		http.MethodPost,
		httpServer.URL+"/api/projects",
		strings.NewReader(`{"content":"seed"}`),
	)
	projectRequest.Header.Set("Content-Type", "application/json")
	projectRequest.Header.Set("X-Test-User", "alice")
	projectResponse, err := httpServer.Client().Do(projectRequest)
	if err != nil {
		t.Fatal(err)
	}
	var workspace ProjectWorkspace
	if err := json.NewDecoder(projectResponse.Body).Decode(&workspace); err != nil {
		t.Fatal(err)
	}
	_ = projectResponse.Body.Close()
	if _, err := pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id = NULL WHERE id = $1`,
		workspace.ChatID,
	); err != nil {
		t.Fatal(err)
	}

	const faultMarker = "db-secret-failure-marker"
	_, err = pool.Exec(t.Context(), `
		CREATE FUNCTION reject_agent_result() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.role = 'assistant' THEN RAISE EXCEPTION '`+faultMarker+`'; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER reject_agent_result BEFORE INSERT ON messages
		FOR EACH ROW EXECUTE FUNCTION reject_agent_result();
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = pool.Exec(
			context.Background(),
			`DROP TRIGGER reject_agent_result ON messages; DROP FUNCTION reject_agent_result()`,
		)
	}()

	startRequest, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/api/agent-runs", strings.NewReader(
		`{"chatId":"`+workspace.ChatID+`","task":"trigger failure","scenario":"zero"}`,
	))
	startRequest.Header.Set("Content-Type", "application/json")
	startRequest.Header.Set("X-Test-User", "alice")
	startRequest.Header.Set("Idempotency-Key", "persist-failure")
	startResponse, err := httpServer.Client().Do(startRequest)
	if err != nil {
		t.Fatal(err)
	}
	var run AgentRun
	if err := json.NewDecoder(startResponse.Body).Decode(&run); err != nil {
		t.Fatal(err)
	}
	_ = startResponse.Body.Close()

	executeRequest, _ := http.NewRequest(
		http.MethodPost,
		httpServer.URL+"/api/agent-runs/"+run.ID+"/events",
		strings.NewReader(
			`{"task":"trigger failure","scenario":"zero"}`,
		),
	)
	executeRequest.Header.Set("Content-Type", "application/json")
	executeRequest.Header.Set("X-Test-User", "alice")
	executeRequest.Header.Set("Idempotency-Key", "persist-failure")
	executeResponse, err := httpServer.Client().Do(executeRequest)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := io.ReadAll(executeResponse.Body)
	_ = executeResponse.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if executeResponse.StatusCode != http.StatusOK ||
		!strings.Contains(string(stream), `"code":"persistence_unconfirmed"`) ||
		strings.Contains(string(stream), faultMarker) ||
		strings.Contains(string(stream), "agent.done.v1") {
		t.Fatalf(
			"post-header persistence error leaked details or lost uncertainty: %d %s",
			executeResponse.StatusCode,
			stream,
		)
	}

	var status string
	if err := pool.QueryRow(t.Context(), `SELECT status FROM agent_runs WHERE id = $1`, run.ID).
		Scan(&status); err != nil {
		t.Fatal(err)
	}
	var attempts, assistantMessages int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_attempts WHERE run_id = $1`, run.ID).
		Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM messages WHERE chat_id = $1 AND role = 'assistant'`, workspace.ChatID).
		Scan(&assistantMessages); err != nil {
		t.Fatal(err)
	}
	if status != "running" || attempts != 1 || assistantMessages != 0 {
		t.Fatalf("fault outcome status=%s attempts=%d assistantMessages=%d", status, attempts, assistantMessages)
	}
}
