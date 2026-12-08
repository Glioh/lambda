package openai_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/ai/mockllm"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

func TestProviderLogsCorrelationWithoutContent(t *testing.T) {
	mock := mockllm.New(mockllm.Config{TokensMin: 1, TokensMax: 1})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", "provider-test")
		mock.ServeHTTP(w, r)
	}))
	defer server.Close()

	var output bytes.Buffer

	logger := slog.New(slog.NewJSONHandler(&output, nil)).
		With("request_id", "request-test", "user_id", "user-test", "project_id", "project-test", "chat_id", "chat-test")

	ctx := telemetry.WithLogger(t.Context(), logger)
	model := openai.NewModel(server.Client(), "mock", server.URL+"/v1", "model-test")
	for _, err := range model.Stream(ctx, ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: "PRIVATE PROMPT"}}}) {
		if err != nil {
			t.Fatal(err)
		}
	}

	for _, field := range []string{"request-test", "provider-test", "user-test", "project-test", "chat-test", "model-test", "latency_ms"} {
		if !strings.Contains(output.String(), field) {
			t.Fatalf("missing %s", field)
		}
	}

	if strings.Contains(output.String(), "PRIVATE PROMPT") {
		t.Fatal("prompt logged")
	}
}
