// Package mockllm is an OpenAI-compatible Chat Completions server with configurable
// latency, response length and failures, for tests and benchmarks. It never calls a real
// model: a response is a fixed sequence of words (Tokens).
package mockllm

import (
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Config sets how the server behaves. Each delay is drawn uniformly from its base ± its
// jitter, never below zero; each response length from [TokensMin, TokensMax], capped by
// the request's max_completion_tokens or max_tokens.
type Config struct {
	// TTFT is the time from the request to the first token, or to an injected failure.
	TTFT       time.Duration
	TTFTJitter time.Duration
	// ITL is the time between consecutive tokens.
	ITL       time.Duration
	ITLJitter time.Duration
	TokensMin int
	TokensMax int
	// ErrorRate is the fraction of requests, from 0 to 1, answered with HTTP 500.
	ErrorRate float64
	// Script, when set, answers every streamed request with its Reply (text or tool calls)
	// instead of the fixed vocabulary. It is for tests of tool-calling clients only.
	Script func(ScriptRequest) Reply `json:"-"`
}

// Stats counts the requests a Server has handled.
type Stats struct {
	Requests      int64 `json:"requests"`
	Streaming     int64 `json:"streaming"`
	ActiveStreams int64 `json:"activeStreams"`
	Errors        int64 `json:"errors"`
	Aborted       int64 `json:"aborted"`
}

// Server serves POST /v1/chat/completions, streamed or not, and GET /__mock/stats.
// Clients use http://host/v1 as their OpenAI base URL.
type Server struct {
	config        Config
	mux           *http.ServeMux
	requests      atomic.Int64
	streaming     atomic.Int64
	activeStreams atomic.Int64
	errors        atomic.Int64
	aborted       atomic.Int64
}

// New builds a Server.
func New(config Config) *Server {
	s := &Server{config: config, mux: http.NewServeMux()}
	s.mux.HandleFunc("POST /v1/chat/completions", s.completions)
	s.mux.HandleFunc("GET /__mock/stats", s.stats)

	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// Stats returns the counts so far.
func (s *Server) Stats() Stats {
	return Stats{
		Requests:      s.requests.Load(),
		Streaming:     s.streaming.Load(),
		ActiveStreams: s.activeStreams.Load(),
		Errors:        s.errors.Load(),
		Aborted:       s.aborted.Load(),
	}
}

var words = strings.Fields( //nolint:gochecknoglobals // read-only response vocabulary
	"the a model response streams tokens while lambda persists chats context window summary " +
		"request latency user message project workspace answer explains detail example code " +
		"function value result",
)

// Tokens returns the first n tokens every response is made of, in order.
func Tokens(n int) []string {
	tokens := make([]string, n)
	for i := range tokens {
		tokens[i] = words[i%len(words)]
		if i > 0 {
			tokens[i] = " " + tokens[i]
		}
	}

	return tokens
}

const maxRequestBytes = 1 << 20

type completionRequest struct {
	Stream              bool `json:"stream"`
	MaxTokens           int  `json:"max_tokens"`
	MaxCompletionTokens int  `json:"max_completion_tokens"`
}

func (s *Server) completions(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)

	// Read the body to its end: only then does net/http watch the connection and cancel
	// r.Context() when the client goes away, as a real provider notices an abort.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))

	var request completionRequest
	if err != nil || json.Unmarshal(body, &request) != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("invalid request body"))
		return
	}

	maxTokens := request.MaxCompletionTokens
	if maxTokens == 0 {
		maxTokens = request.MaxTokens
	}

	if rand.Float64() < s.config.ErrorRate { //nolint:gosec // simulated failures need no secure randomness
		s.errors.Add(1)

		if s.sleep(r, s.config.TTFT, s.config.TTFTJitter) {
			writeJSON(w, http.StatusInternalServerError, errorBody("Injected mock failure"))
		}

		return
	}

	if s.config.Script != nil {
		s.scripted(w, r, body)
		return
	}

	tokens, finishReason := s.tokenCount(maxTokens)
	if request.Stream {
		s.stream(w, r, tokens, finishReason)
		return
	}

	if s.sleep(r, s.config.TTFT, s.config.TTFTJitter) {
		writeJSON(w, http.StatusOK, map[string]any{
			"object": "chat.completion",
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": strings.Join(Tokens(tokens), "")},
				"finish_reason": finishReason,
			}},
		})
	}
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request, tokens int, finishReason string) {
	s.streaming.Add(1)
	s.activeStreams.Add(1)
	defer s.activeStreams.Add(-1)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	controller := http.NewResponseController(w)
	if controller.Flush() != nil || !s.sleep(r, s.config.TTFT, s.config.TTFTJitter) {
		return
	}

	for i, token := range Tokens(tokens) {
		if i > 0 && !s.sleep(r, s.config.ITL, s.config.ITLJitter) {
			return
		}

		if !s.send(w, r, chunk(map[string]any{"content": token}, nil)) {
			return
		}
	}

	if s.send(w, r, chunk(map[string]any{}, finishReason)) {
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}
}

func chunk(delta map[string]any, finishReason any) any {
	return map[string]any{
		"object":  "chat.completion.chunk",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finishReason}},
	}
}

// send writes one server-sent event and flushes it, counting the request as aborted and
// returning false if the client has gone.
func (s *Server) send(w http.ResponseWriter, r *http.Request, data any) bool {
	payload, err := json.Marshal(data)
	if err == nil {
		_, err = w.Write([]byte("data: " + string(payload) + "\n\n"))
	}

	if err == nil {
		err = http.NewResponseController(w).Flush()
	}

	if err != nil || r.Context().Err() != nil {
		s.aborted.Add(1)
		return false
	}

	return true
}

// sleep waits base ± jitter, counting the request as aborted and returning false if the
// client goes first.
func (s *Server) sleep(r *http.Request, base, jitter time.Duration) bool {
	delay := base
	if jitter > 0 {
		delay += time.Duration(rand.Int64N(int64(2*jitter)+1)) - jitter //nolint:gosec // simulated latency
	}

	timer := time.NewTimer(max(delay, 0))
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-r.Context().Done():
		s.aborted.Add(1)
		return false
	}
}

func (s *Server) tokenCount(maxTokens int) (int, string) {
	count := s.config.TokensMin
	if spread := s.config.TokensMax - s.config.TokensMin; spread > 0 {
		count += rand.IntN(spread + 1) //nolint:gosec // simulated response length
	}

	if maxTokens > 0 && maxTokens < count {
		return maxTokens, "length"
	}

	return count, "stop"
}

func (s *Server) stats(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Stats

		Config map[string]any `json:"config"`
	}{
		Stats: s.Stats(),
		Config: map[string]any{
			"ttftMs":       s.config.TTFT.Milliseconds(),
			"ttftJitterMs": s.config.TTFTJitter.Milliseconds(),
			"itlMs":        s.config.ITL.Milliseconds(),
			"itlJitterMs":  s.config.ITLJitter.Milliseconds(),
			"tokensMin":    s.config.TokensMin,
			"tokensMax":    s.config.TokensMax,
			"errorRate":    s.config.ErrorRate,
		},
	})
}

func errorBody(message string) any {
	return map[string]any{"error": map[string]any{"message": message, "type": "server_error"}}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
