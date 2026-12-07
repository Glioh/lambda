package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/goleak"
)

// Serve owns the server's goroutines and its shutdown; none may outlive the tests.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

// pipeListener is an in-memory net.Listener. Real sockets block outside synctest's
// control, so tests that need its fake clock connect through net.Pipe instead.
type pipeListener struct {
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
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

// client returns an HTTP client whose connections are served by l.
func (l *pipeListener) client() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			server, client := net.Pipe()
			select {
			case l.conns <- server:
				return client, nil
			case <-l.closed:
				return nil, net.ErrClosed
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}}
}

// startRequest sends GET / through client and reports the response status, or the error.
func startRequest(ctx context.Context, client *http.Client) <-chan error {
	done := make(chan error, 1)

	go func() {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://lambda.test/", nil)
		if err == nil {
			var response *http.Response
			if response, err = client.Do(request); err == nil {
				_ = response.Body.Close()
				if response.StatusCode != http.StatusNoContent {
					err = errors.New(response.Status)
				}
			}
		}

		done <- err
	}()

	return done
}

func TestShutdownDrainsRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := newPipeListener()
		ctx, cancel := context.WithCancel(t.Context())
		entered, release := make(chan struct{}), make(chan struct{})

		served := make(chan error, 1)
		go func() {
			served <- Serve(ctx, listener, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				close(entered)
				<-release
				w.WriteHeader(http.StatusNoContent)
			}), slog.New(slog.DiscardHandler))
		}()

		client := listener.client()
		response := startRequest(t.Context(), client)

		<-entered
		cancel()
		synctest.Wait()

		select {
		case err := <-served:
			t.Fatalf("Serve returned while a request was in flight: %v", err)
		default:
		}

		close(release)

		if err := <-response; err != nil {
			t.Fatalf("drained request failed: %v", err)
		}

		if err := <-served; err != nil {
			t.Fatalf("Serve: %v", err)
		}

		client.CloseIdleConnections()
	})
}

func TestShutdownGivesUpOnARequestAfterTheTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := newPipeListener()
		ctx, cancel := context.WithCancel(t.Context())
		entered := make(chan struct{})

		served := make(chan error, 1)
		go func() {
			served <- Serve(ctx, listener, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				close(entered)
				<-r.Context().Done() // Never finishes on its own.
			}), slog.New(slog.DiscardHandler))
		}()

		client := listener.client()
		response := startRequest(t.Context(), client)

		<-entered

		start := time.Now()

		cancel()

		var err error
		select {
		case err = <-served:
		case <-time.After(2 * shutdownTimeout): // Fake time: fails at once rather than hanging.
			t.Fatal("Serve did not return after the shutdown timeout")
		}

		if elapsed := time.Since(start); elapsed != shutdownTimeout {
			t.Fatalf("Serve returned after %s, want the %s shutdown timeout", elapsed, shutdownTimeout)
		}

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Serve: %v, want the shutdown deadline", err)
		}

		if err := <-response; err == nil {
			t.Fatal("the stuck request got a response, want its connection closed")
		}

		client.CloseIdleConnections()
	})
}

func TestServeFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	if err := Serve(
		context.Background(),
		listener,
		http.NotFoundHandler(),
		slog.New(slog.DiscardHandler),
	); err == nil {
		t.Fatal("expected closed listener error")
	}
}
