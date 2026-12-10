//nolint:wsl_v5 // These integration tests keep request setup and assertions together.
package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/database/databasetest" //nolint:depguard // Test-only PostgreSQL fixture.
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/secrets"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func secretServer(t *testing.T, enabled bool) (*httptest.Server, *lockedBuffer) {
	t.Helper()
	pool := databasetest.New(t)
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	credits := usage.NewService(pool)
	projects := project.NewService(pool)

	var store *secrets.Service
	if enabled {
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		ring, err := secrets.NewKeyring("k1", map[string][]byte{"k1": key})
		if err != nil {
			t.Fatal(err)
		}
		store = secrets.NewService(pool, ring, logger)
	}

	server := NewServer(Dependencies{
		Authenticator: lifecycleAuthenticator{},
		Users:         user.NewService(pool, lifecycleDirectory{}, logger),
		Usage:         credits,
		Projects:      projects,
		Chats:         chat.NewService(pool, projects, credits),
		Logger:        logger,
		Secrets:       store,
	})
	handler, _ := server.Routes()
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)

	return httpServer, logs
}

func secretRequest(t *testing.T, server *httptest.Server, who, method, path, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("X-Test-User", who)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(data)
}

func secretBody(value string) string {
	encoded, _ := json.Marshal(map[string]string{"value": value})
	return string(encoded)
}

// No response or log line ever contains a stored, rejected or oversized value, and one User's
// requests never see or change another's secret.
func TestSecretRoutesAreWriteOnlyAndOwnerScoped(t *testing.T) {
	server, logs := secretServer(t, true)
	const canary = "ghp_http_canary_do_not_leak_0123456789"
	var bodies []string
	call := func(who, method, path, body string, want int) string {
		t.Helper()
		status, response := secretRequest(t, server, who, method, path, body)
		if status != want {
			t.Fatalf("%s %s as %s: status %d want %d: %s", method, path, who, status, want, response)
		}
		bodies = append(bodies, response)
		return response
	}

	created := call("alice", http.MethodPut, "/api/secrets/github_mcp", secretBody(canary), http.StatusOK)
	var metadata Secret
	if err := json.Unmarshal([]byte(created), &metadata); err != nil || metadata.Version != 1 || metadata.Revoked {
		t.Fatalf("created=%s err=%v", created, err)
	}
	if replaced := call(
		"alice",
		http.MethodPut,
		"/api/secrets/github_mcp",
		secretBody(canary+"x"),
		http.StatusOK,
	); !strings.Contains(
		replaced,
		`"version":2`,
	) {
		t.Fatalf("replaced=%s", replaced)
	}

	// Rejections never echo the value: invalid characters, too long, and over the body cap.
	call("alice", http.MethodPut, "/api/secrets/github_mcp", secretBody(canary+" with space"), http.StatusBadRequest)
	call("alice", http.MethodPut, "/api/secrets/github_mcp",
		secretBody(strings.Repeat(canary, secrets.MaxValueBytes/len(canary)+1)), http.StatusBadRequest)
	call("alice", http.MethodPut, "/api/secrets/github_mcp",
		secretBody(strings.Repeat(canary, 2*secrets.MaxValueBytes/len(canary))), http.StatusRequestEntityTooLarge)
	for _, body := range []string{
		`{"value":"` + canary + `","extra":1}`, `{"value":["` + canary + `"]}`, `{"value":"` + canary,
		`{"value":"` + canary + `"} {"value":"x"}`, `["` + canary + `"]`, `{"other":"` + canary + `"}`, ``,
	} {
		call("alice", http.MethodPut, "/api/secrets/github_mcp", body, http.StatusBadRequest)
	}
	call("alice", http.MethodPut, "/api/secrets/aws", secretBody(canary), http.StatusUnprocessableEntity)

	if list := call(
		"alice",
		http.MethodGet,
		"/api/secrets",
		"",
		http.StatusOK,
	); !strings.Contains(
		list,
		`"purpose":"github_mcp"`,
	) {
		t.Fatalf("list=%s", list)
	}
	var bobList SecretListOutput
	if err := json.Unmarshal([]byte(call("bob", http.MethodGet, "/api/secrets", "", http.StatusOK)),
		&bobList.Body); err != nil || len(bobList.Body.Secrets) != 0 {
		t.Fatalf("bob sees alice's secrets: %+v err=%v", bobList.Body, err)
	}
	call("bob", http.MethodPost, "/api/secrets/github_mcp/revoke", "", http.StatusNotFound)
	call("bob", http.MethodDelete, "/api/secrets/github_mcp", "", http.StatusNotFound)

	if revoked := call(
		"alice",
		http.MethodPost,
		"/api/secrets/github_mcp/revoke",
		"",
		http.StatusOK,
	); !strings.Contains(
		revoked,
		`"revoked":true`,
	) {
		t.Fatalf("revoked=%s", revoked)
	}
	call("alice", http.MethodDelete, "/api/secrets/github_mcp", "", http.StatusNoContent)
	call("alice", http.MethodDelete, "/api/secrets/github_mcp", "", http.StatusNotFound)

	for i, body := range bodies {
		if strings.Contains(body, canary) {
			t.Errorf("response %d contains the value: %s", i, body)
		}
	}
	if strings.Contains(logs.String(), canary) {
		t.Error("logs contain the value")
	}
}

func TestSecretRoutesUnavailableWithoutKeyRing(t *testing.T) {
	server, _ := secretServer(t, false)
	if status, body := secretRequest(
		t,
		server,
		"alice",
		http.MethodPut,
		"/api/secrets/github_mcp",
		secretBody(
			"ghp_unavailable",
		),
	); status != http.StatusServiceUnavailable || strings.Contains(body, "ghp_unavailable") {
		t.Fatalf("status=%d body=%s", status, body)
	}
	if status, _ := secretRequest(
		t,
		server,
		"",
		http.MethodGet,
		"/api/secrets",
		"",
	); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d", status)
	}
}
