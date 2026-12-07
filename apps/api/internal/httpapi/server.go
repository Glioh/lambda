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

// Dependencies are the services handlers call. Serving requests needs all of them;
// exporting the OpenAPI document needs none.
type Dependencies struct {
	Authenticator Authenticator
	Users         *user.Service
	Usage         *usage.Service
	// Logger receives request failures that are not the caller's fault.
	Logger *slog.Logger
}

// Server holds the dependencies handlers use; handlers are methods on it.
type Server struct {
	authenticator Authenticator
	users         *user.Service
	usage         *usage.Service
	logger        *slog.Logger
}

// NewServer constructs the HTTP transport.
func NewServer(deps Dependencies) *Server {
	return &Server{authenticator: deps.Authenticator, users: deps.Users, usage: deps.Usage, logger: deps.Logger}
}

// shutdownTimeout is how long in-flight requests get to finish once shutdown starts.
// Connections still open after it are closed.
const shutdownTimeout = 10 * time.Second

// Serve runs handler on listener until ctx is cancelled, then drains in-flight requests.
func Serve(
	ctx context.Context,
	listener net.Listener,
	handler http.Handler,
	logger *slog.Logger,
) error {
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
		logger.InfoContext(ctx, "API server shutting down")
		// ctx is already cancelled here, so Shutdown gets a context that keeps ctx's
		// values but not its cancellation; shutdownTimeout bounds the drain.
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()

		err := srv.Shutdown(shutdownCtx)
		if err != nil {
			err = errors.Join(err, srv.Close())
		}

		stopped <- err
	}()

	logger.InfoContext(ctx, "API server listening", "address", listener.Addr().String())
	err := srv.Serve(listener)

	cancel()

	shutdownErr := <-stopped
	if !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(err, shutdownErr)
	}

	return shutdownErr
}
