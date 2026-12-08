package test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/ai/mockllm"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func TestCompletionSSE(t *testing.T) {
	pool := databasetest.New(t)
	credits := usage.NewService(pool)
	projects := project.NewService(pool)
	chats := chat.NewService(pool, projects, credits)

	provider := httptest.NewServer(mockllm.New(mockllm.Config{TokensMin: 3, TokensMax: 3}))
	defer provider.Close()

	model := openai.NewModel(provider.Client(), "test", provider.URL+"/v1", "test")
	handler, _ := httpapi.NewServer(httpapi.Dependencies{Authenticator: headerAuthenticator{}, Users: user.NewService(pool, linkedDirectory{}, slog.New(slog.DiscardHandler)), Usage: credits, Projects: projects, Chats: chats, Completions: chat.NewCompletion(chats, model, nil, time.Second, time.Second), Logger: slog.New(slog.DiscardHandler)}).
		Routes()

	srv := httptest.NewServer(handler)
	defer srv.Close()

	var workspace httpapi.ProjectWorkspace
	expect(
		t,
		"start",
		call(t, srv, "alice", http.MethodPost, "/api/projects", map[string]string{"content": "hello"}, &workspace),
		201,
	)
	path := "/api/chats/" + workspace.ChatID + "/completions"
	expect(t, "private", call(t, srv, "bob", http.MethodPost, path, nil, nil), 404)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("X-Test-User", "alice")

	response, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}

	if response.StatusCode != 200 || response.Header.Get("Content-Type") != "text/event-stream" ||
		!strings.Contains(string(body), "event: status\ndata: {\"status\":\"thinking\"}") ||
		!strings.HasSuffix(string(body), "data: [DONE]\n\n") {
		t.Fatalf("bad SSE %d %s", response.StatusCode, body)
	}

	expect(t, "replay", call(t, srv, "alice", http.MethodPost, path, nil, nil), 409)
	expect(
		t,
		"new paid generation",
		call(t, srv, "alice", http.MethodPost, "/api/projects", map[string]string{"content": "another"}, &workspace),
		201,
	)

	if _, err := pool.Exec(t.Context(), `CREATE FUNCTION fail_completion_save() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'persistence rejected' USING ERRCODE='23514'; END $$;
 CREATE TRIGGER completion_failure BEFORE INSERT ON messages FOR EACH ROW EXECUTE FUNCTION fail_completion_save();`); err != nil {
		t.Fatal(err)
	}

	failureReq, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		srv.URL+"/api/chats/"+workspace.ChatID+"/completions",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	failureReq.Header.Set("X-Test-User", "alice")

	failure, err := srv.Client().Do(failureReq)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = failure.Body.Close() }()

	failedBody, err := io.ReadAll(failure.Body)
	if err != nil {
		t.Fatal(err)
	}

	frames := string(failedBody)
	if !strings.Contains(frames, "persistence_unconfirmed") || !strings.Contains(frames, "token") ||
		!strings.HasSuffix(frames, "data: [DONE]\n\n") || strings.Contains(frames, "event: completion") {
		t.Fatalf("save failure reported success: %s", frames)
	}

	expect(
		t,
		"failed save stays consumed",
		call(t, srv, "alice", http.MethodPost, "/api/chats/"+workspace.ChatID+"/completions", nil, nil),
		409,
	)
}
