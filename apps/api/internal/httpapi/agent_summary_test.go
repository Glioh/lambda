//nolint:wsl_v5 // Keep the HTTP lifecycle and assertions together.
package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/artifact"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest" //nolint:depguard // Test-only PostgreSQL fixture.
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/sandbox"
	"github.com/Glioh/lambda/apps/api/internal/sandbox/sandboxtest"
	"github.com/Glioh/lambda/apps/api/internal/storage/storagetest"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func TestAgentProgressArtifactRetrievalAndKillSwitchHTTP(t *testing.T) {
	pool := databasetest.New(t)
	logger := slog.New(slog.DiscardHandler)
	objects := storagetest.New()
	atts := attachment.NewService(pool, objects, logger)
	credits := usage.NewService(pool)
	projects := project.NewService(pool, atts)
	chats := chat.NewService(pool, projects, credits, atts)
	users := user.NewService(pool, lifecycleDirectory{}, logger)
	runs := agent.NewService(pool, chats)
	owner, err := users.Provision(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := chats.Start(t.Context(), owner, "seed", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(
		t.Context(),
		`UPDATE chats SET pending_generation_id=NULL WHERE id=$1`,
		workspace.ChatID,
	); err != nil {
		t.Fatal(err)
	}
	fake := sandboxtest.NewFiles()
	boxes, err := sandbox.NewService(
		pool,
		fake,
		sandbox.Config{TemplateID: "fixture", ConfigVersion: "fixture-v1", Env: "test"},
		logger,
	)
	if err != nil {
		t.Fatal(err)
	}
	artifacts, err := artifact.NewService(pool, boxes, atts, objects, artifact.Limits{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	runs.SetContextArtifacts(artifacts)
	input := []byte(`{"task":"read demo resources","scenario":"batch"}`)
	run, _, err := runs.Start(t.Context(), owner, workspace.ChatID, "request-1", "mock-v1", input)
	if err != nil {
		t.Fatal(err)
	}
	file, err := artifacts.PublishJSON(
		t.Context(),
		owner.ID,
		run.ID,
		"result.json",
		json.RawMessage(`{"value":"safe"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(Dependencies{
		Attachments:           atts,
		Authenticator:         lifecycleAuthenticator{},
		Users:                 users,
		Usage:                 credits,
		Projects:              projects,
		Chats:                 chats,
		AgentRuns:             runs,
		AgentEngineeringUsers: []string{"alice", "bob"},
		Logger:                logger,
	})
	handler, _ := server.Routes()
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	request := func(method, path, who string, body []byte) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, host.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Test-User", who)
		req.Header.Set("Idempotency-Key", "request-1")
		req.Header.Set("Content-Type", "application/json")
		response, err := host.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, data
	}
	base := "/api/agent-runs/" + run.ID.String()
	if status, data := request(
		http.MethodPost,
		base+"/events",
		"alice",
		input,
	); status != 200 || !bytes.Contains(data, []byte("agent.progress.v1")) ||
		!bytes.Contains(data, []byte("succeeded")) {
		t.Fatalf("progress %d: %s", status, data)
	}
	status, data := request(http.MethodGet, base+"/summary", "alice", nil)
	var summary agent.RunSummary
	if status != 200 || json.Unmarshal(data, &summary) != nil || summary.ModelCalls != 2 ||
		summary.ToolsCompleted != 2 ||
		len(summary.Artifacts) != 1 {
		t.Fatalf("summary %d: %s", status, data)
	}
	if bytes.Contains(data, []byte("object_key")) || bytes.Contains(data, []byte("continuation")) {
		t.Fatal("private metadata exposed")
	}
	path := base + "/artifacts/" + file.ID.String()
	if status, data = request(http.MethodGet, path, "alice", nil); status != 200 || string(data) != `{"value":"safe"}` {
		t.Fatalf("download %d %s", status, data)
	}
	if status, _ = request(http.MethodGet, path, "bob", nil); status != 404 {
		t.Fatalf("foreign download: %d", status)
	}
	if os.Getenv("LAMBDA_AH5_CLIENT_E2E") == "1" {
		root, err := filepath.Abs("../../../../")
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext( //nolint:gosec // Fixed script, httptest origin and server-generated UUID arguments; no shell.
			t.Context(),
			"node",
			"--import",
			"tsx",
			"test/agent-preview.e2e.mts",
			host.URL,
			workspace.ChatID.String(),
			run.ID.String(),
			file.ID.String(),
		)
		cmd.Dir = root
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("generated client E2E: %s %v", output, err)
		}
		t.Log(string(output))
	}
	runs.SetControls(agent.Controls{Disabled: true})
	if status, data = request(
		http.MethodGet,
		"/api/agent-capabilities",
		"alice",
		nil,
	); status != 200 ||
		!strings.Contains(string(data), `"enabled":false`) {
		t.Fatalf("kill capabilities: %d %s", status, data)
	}
	if status, _ = request(http.MethodGet, base, "alice", nil); status != 200 {
		t.Fatal("kill blocked state reconciliation")
	}
	if status, _ = request(http.MethodGet, "/api/agent-operations", "alice", nil); status != 200 {
		t.Fatal("kill blocked operator diagnostics")
	}
	balance, err := credits.Status(t.Context(), owner)
	if err != nil || balance.Remaining != 9 {
		t.Fatalf("Chat charged by agent: %+v %v", balance, err)
	}
	if status, _ = request(
		http.MethodPost,
		"/api/chats/"+workspace.ChatID.String()+"/messages",
		"alice",
		[]byte(`{"content":"ordinary Chat still works"}`),
	); status != 201 {
		t.Fatalf("Chat fallback blocked by kill switch: %d", status)
	}
	balance, err = credits.Status(t.Context(), owner)
	if err != nil || balance.Remaining != 8 {
		t.Fatalf("ordinary Chat charge changed: %+v %v", balance, err)
	}
	if status, _ = request(http.MethodDelete, "/api/projects/"+workspace.ID.String(), "alice", nil); status != 204 {
		t.Fatalf("delete: %d", status)
	}
	if status, _ = request(http.MethodGet, path, "alice", nil); status != 404 {
		t.Fatal("artifact survived deletion")
	}
	if len(fake.Creates()) != 0 {
		t.Fatal("HTTP artifact retrieval allocated a VM")
	}
}
