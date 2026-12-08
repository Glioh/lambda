package openai_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/ai/mockllm"
	"github.com/Glioh/lambda/apps/api/internal/ai/openai"
)

// serve runs handler over in-memory connections, which unlike real sockets let a
// synctest bubble's fake clock advance, and returns a Model that sends requests to it.
// The server stops when the test ends.
func serve(t *testing.T, handler http.Handler) *openai.Model {
	t.Helper()

	listener := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	served := make(chan struct{})

	go func() {
		defer close(served)

		_ = srv.Serve(listener)
	}()

	transport := &http.Transport{DialContext: listener.dial}

	t.Cleanup(func() {
		transport.CloseIdleConnections()

		_ = srv.Close()

		<-served
	})

	return openai.NewModel(&http.Client{Transport: transport}, "test-key", "http://mock.test/v1", "test-model")
}

type pipeListener struct {
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	server, client := net.Pipe()

	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (*pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func question() ai.Request {
	return ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: "Hi"}}}
}

func collect(ctx context.Context, model ai.Model, request ai.Request) ([]string, error) {
	var tokens []string

	for token, err := range model.Stream(ctx, request) {
		if err != nil {
			return tokens, err
		}

		tokens = append(tokens, token)
	}

	return tokens, nil
}

func TestStreamYieldsTokensInOrderAsTheyArrive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttft, itl = 300 * time.Millisecond, 20 * time.Millisecond

		mock := mockllm.New(mockllm.Config{TTFT: ttft, ITL: itl, TokensMin: 5, TokensMax: 5})
		model := serve(t, mock)
		start := time.Now()

		var arrivals []time.Duration

		tokens := []string{}

		for token, err := range model.Stream(t.Context(), question()) {
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}

			tokens = append(tokens, token)
			arrivals = append(arrivals, time.Since(start))
		}

		if want := mockllm.Tokens(5); !slices.Equal(tokens, want) {
			t.Fatalf("tokens = %q, want %q", tokens, want)
		}

		for i, arrival := range arrivals {
			if want := ttft + time.Duration(i)*itl; arrival != want {
				t.Fatalf("token %d arrived after %s, want %s", i, arrival, want)
			}
		}
	})
}

func TestStreamSendsTheModelMessagesAndMaxTokens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mock := mockllm.New(mockllm.Config{TokensMin: 50, TokensMax: 50})

		var body map[string]any

		model := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)

			if r.Header.Get("Authorization") != "Bearer test-key" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}

			r.Body = io.NopCloser(strings.NewReader(string(raw)))
			mock.ServeHTTP(w, r)
		}))

		tokens, err := collect(t.Context(), model, ai.Request{
			Messages: []ai.Message{
				{Role: ai.RoleSystem, Content: "Be brief."},
				{Role: ai.RoleUser, Content: "Hi"},
				{Role: ai.RoleAssistant, Content: "Hello"},
				{Role: ai.RoleUser, Content: "Name a color"},
			},
			MaxTokens: 3,
		})
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}

		if want := mockllm.Tokens(3); !slices.Equal(tokens, want) {
			t.Fatalf("tokens = %q, want %q", tokens, want)
		}

		got, _ := json.Marshal(map[string]any{
			"model":                 body["model"],
			"messages":              body["messages"],
			"max_completion_tokens": body["max_completion_tokens"],
			"stream":                body["stream"],
		})
		want := `{"max_completion_tokens":3,"messages":[` +
			`{"content":"Be brief.","role":"system"},{"content":"Hi","role":"user"},` +
			`{"content":"Hello","role":"assistant"},{"content":"Name a color","role":"user"}],` +
			`"model":"test-model","stream":true}`

		if string(got) != want {
			t.Fatalf("request = %s\nwant      %s", got, want)
		}
	})
}

func TestCancellingTheContextAbortsTheUpstreamRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mock := mockllm.New(mockllm.Config{ITL: time.Second, TokensMin: 10, TokensMax: 10})
		model := serve(t, mock)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var (
			tokens []string
			err    error
		)

		for token, streamErr := range model.Stream(ctx, question()) {
			if streamErr != nil {
				err = streamErr
				break
			}

			tokens = append(tokens, token)
			if len(tokens) == 2 {
				cancel()
			}
		}

		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}

		if want := mockllm.Tokens(2); !slices.Equal(tokens, want) {
			t.Fatalf("tokens = %q, want %q", tokens, want)
		}

		synctest.Wait()
		assertAborted(t, mock)
	})
}

func TestBreakingOutOfTheStreamAbortsTheUpstreamRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mock := mockllm.New(mockllm.Config{ITL: time.Second, TokensMin: 10, TokensMax: 10})
		model := serve(t, mock)

		for _, err := range model.Stream(t.Context(), question()) {
			if err != nil {
				t.Fatalf("Stream: %v", err)
			}

			break
		}

		synctest.Wait()
		assertAborted(t, mock)
	})
}

func TestTimeoutAbortsTheUpstreamRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = time.Second

		mock := mockllm.New(mockllm.Config{TTFT: time.Minute, TokensMin: 10, TokensMax: 10})
		model := serve(t, mock)
		ctx, cancel := context.WithTimeout(t.Context(), timeout)

		defer cancel()

		start := time.Now()

		tokens, err := collect(ctx, model, question())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}

		if len(tokens) != 0 || time.Since(start) != timeout {
			t.Fatalf("got %d tokens after %s, want none after %s", len(tokens), time.Since(start), timeout)
		}

		synctest.Wait()
		assertAborted(t, mock)
	})
}

func assertAborted(t *testing.T, mock *mockllm.Server) {
	t.Helper()

	if stats := mock.Stats(); stats.Aborted != 1 || stats.ActiveStreams != 0 {
		t.Fatalf("mock stats = %+v, want one aborted request and no active streams", stats)
	}
}

func TestProviderFailureIsReturnedWithoutRetrying(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mock := mockllm.New(mockllm.Config{TokensMin: 10, TokensMax: 10, ErrorRate: 1})
		model := serve(t, mock)

		tokens, err := collect(t.Context(), model, question())
		if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want a provider failure", err)
		}

		if len(tokens) != 0 || mock.Stats().Requests != 1 {
			t.Fatalf("got %d tokens from %d requests, want none from 1", len(tokens), mock.Stats().Requests)
		}
	})
}

func TestStreamEndingWithoutAFinishReasonIsIncomplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		model := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"Hel"}}]}`+"\n\n")
		}))

		tokens, err := collect(t.Context(), model, question())
		if !errors.Is(err, ai.ErrIncomplete) || !slices.Equal(tokens, []string{"Hel"}) {
			t.Fatalf("got %q, %v; want the partial response and ai.ErrIncomplete", tokens, err)
		}
	})
}

func TestUnknownRoleIsRejectedBeforeSending(t *testing.T) {
	model := openai.NewModel(&http.Client{}, "test-key", "http://mock.test/v1", "test-model")

	_, err := collect(t.Context(), model, ai.Request{Messages: []ai.Message{{Role: "tool", Content: "x"}}})
	if err == nil || !strings.Contains(err.Error(), `unknown message role "tool"`) {
		t.Fatalf("err = %v, want an unknown role error", err)
	}
}
