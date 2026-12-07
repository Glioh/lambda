// Package httpapi is Lambda's HTTP transport: routes, request decoding, status and error
// mapping, response serialization, and SSE. It calls domain services and never runs SQL or
// provider SDKs itself (ARCHITECTURE.md §5).
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// Dependencies are the services handlers call. Exporting the OpenAPI document needs none.
type Dependencies struct {
	Authenticator Authenticator
	Users         *user.Service
	Usage         *usage.Service
}

// Server holds the dependencies handlers use; handlers are methods on it.
type Server struct {
	authenticator Authenticator
	users         *user.Service
	usage         *usage.Service
}

// NewServer constructs the HTTP transport.
func NewServer(deps Dependencies) *Server {
	return &Server{authenticator: deps.Authenticator, users: deps.Users, usage: deps.Usage}
}

// Serve runs handler on listener until ctx is cancelled, then drains in-flight requests.
func Serve(ctx context.Context, listener net.Listener, handler http.Handler, logger *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
	stopped := make(chan error, 1)
	go func() {
		<-ctx.Done()
		logger.Info("API server shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdownCtx)
		if err != nil {
			err = errors.Join(err, srv.Close())
		}
		stopped <- err
	}()
	logger.Info("API server listening", "address", listener.Addr().String())
	err := srv.Serve(listener)
	cancel()
	shutdownErr := <-stopped
	if !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(err, shutdownErr)
	}
	return shutdownErr
}
