package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/Glioh/lambda/apps/api/internal/agent"
	"github.com/Glioh/lambda/apps/api/internal/ai"
	"github.com/Glioh/lambda/apps/api/internal/attachment"
	"github.com/Glioh/lambda/apps/api/internal/chat"
	"github.com/Glioh/lambda/apps/api/internal/project"
	"github.com/Glioh/lambda/apps/api/internal/secrets"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

// Dependencies are the services handlers call. Serving requests needs all of them;
// exporting the OpenAPI document needs none.
type Dependencies struct {
	Attachments           *attachment.Service
	Authenticator         Authenticator
	Users                 *user.Service
	Usage                 *usage.Service
	Projects              *project.Service
	Chats                 *chat.Service
	AgentRuns             *agent.Service
	AgentEngineeringUsers []string
	Completions           *chat.Completion
	Logger                *slog.Logger
	// Durable enables detached agent execution; nil keeps it unavailable.
	Durable DurableRuns
	// Secrets is nil when no KEK ring is configured; its routes then answer 503.
	Secrets *secrets.Service
}

// Server holds the dependencies handlers use; handlers are methods on it.
type Server struct {
	attachments           *attachment.Service
	authenticator         Authenticator
	users                 *user.Service
	usage                 *usage.Service
	projects              *project.Service
	chats                 *chat.Service
	agentRuns             *agent.Service
	agentEngineeringUsers map[string]struct{}
	agentModel            func(string) ai.InvocationModel
	completions           *chat.Completion
	logger                *slog.Logger
	durable               DurableRuns
	secrets               *secrets.Service
}

// NewServer constructs the HTTP transport.
func NewServer(deps Dependencies) *Server {
	engineeringUsers := make(map[string]struct{}, len(deps.AgentEngineeringUsers))
	for _, id := range deps.AgentEngineeringUsers {
		engineeringUsers[id] = struct{}{}
	}

	return &Server{
		attachments:           deps.Attachments,
		authenticator:         deps.Authenticator,
		users:                 deps.Users,
		usage:                 deps.Usage,
		projects:              deps.Projects,
		chats:                 deps.Chats,
		agentRuns:             deps.AgentRuns,
		agentEngineeringUsers: engineeringUsers,
		agentModel:            func(scenario string) ai.InvocationModel { return agent.ScriptedModel{Scenario: scenario} },
		completions:           deps.Completions,
		logger:                deps.Logger,
		durable:               deps.Durable,
		secrets:               deps.Secrets,
	}
}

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
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
	stopped := make(chan error, 1)

	go func() {
		<-ctx.Done()
		logger.InfoContext(ctx, "API server shutting down")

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
