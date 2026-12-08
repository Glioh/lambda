package mockllm_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Glioh/lambda/apps/api/internal/ai/mockllm"
)

func post(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(body),
	))

	return recorder
}

func TestNonStreamingCompletionHonorsLegacyMaxTokens(t *testing.T) {
	mock := mockllm.New(mockllm.Config{TokensMin: 20, TokensMax: 20})

	recorder := post(t, mock, `{"model":"m","messages":[],"max_tokens":4}`)

	var response struct {
		Choices []struct {
			Message struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}

	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil || len(response.Choices) != 1 {
		t.Fatalf("status %d, decode error %v, response %+v", recorder.Code, err, response)
	}

	choice := response.Choices[0]
	if want := strings.Join(mockllm.Tokens(4), ""); choice.Message.Content != want || choice.FinishReason != "length" {
		t.Fatalf("choice = %+v, want content %q cut off by length", choice, want)
	}
}

func TestStreamEndsWithStopAndDone(t *testing.T) {
	mock := mockllm.New(mockllm.Config{TokensMin: 2, TokensMax: 2})

	recorder := post(t, mock, `{"stream":true}`)

	want := `data: {"choices":[{"delta":{"content":"the"},"finish_reason":null,"index":0}],` +
		`"object":"chat.completion.chunk"}` + "\n\n" +
		`data: {"choices":[{"delta":{"content":" a"},"finish_reason":null,"index":0}],` +
		`"object":"chat.completion.chunk"}` + "\n\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"stop","index":0}],` +
		`"object":"chat.completion.chunk"}` + "\n\n" +
		"data: [DONE]\n\n"

	if got := recorder.Body.String(); got != want {
		t.Fatalf("stream =\n%s\nwant\n%s", got, want)
	}

	if contentType := recorder.Header().Get("Content-Type"); contentType != "text/event-stream" {
		t.Fatalf("Content-Type = %q", contentType)
	}
}

func TestInjectedFailuresAndStatsEndpoint(t *testing.T) {
	mock := mockllm.New(mockllm.Config{TokensMin: 1, TokensMax: 1, ErrorRate: 1})

	server := httptest.NewServer(mock)
	defer server.Close()

	if recorder := post(t, mock, `{"stream":true}`); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want an injected 500", recorder.Code)
	}

	if recorder := post(t, mock, `not json`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for an invalid body", recorder.Code)
	}

	request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/__mock/stats", nil)

	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("GET stats: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	body, _ := io.ReadAll(response.Body)

	var stats struct {
		mockllm.Stats

		Config struct {
			TTFTMs    int     `json:"ttftMs"`
			ITLMs     int     `json:"itlMs"`
			ErrorRate float64 `json:"errorRate"`
		} `json:"config"`
	}

	if err := json.Unmarshal(body, &stats); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}

	if stats.Requests != 2 || stats.Errors != 1 || stats.Streaming != 0 || stats.Config.ErrorRate != 1 {
		t.Fatalf("stats = %s, want 2 requests, 1 injected error, no streams", body)
	}
}
