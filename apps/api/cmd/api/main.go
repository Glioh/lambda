// Command api is the composition root: it loads configuration, builds infrastructure and
// services, wires them into the HTTP server, and owns startup and shutdown.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/Glioh/lambda/apps/api/internal/auth"
	"github.com/Glioh/lambda/apps/api/internal/config"
	"github.com/Glioh/lambda/apps/api/internal/database"
	"github.com/Glioh/lambda/apps/api/internal/httpapi"
	"github.com/Glioh/lambda/apps/api/internal/usage"
	"github.com/Glioh/lambda/apps/api/internal/user"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("API server failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	server := httpapi.NewServer(httpapi.Dependencies{
		// Fails closed until WorkOS token verification lands (GO-05).
		Authenticator: auth.Unconfigured{},
		Users:         user.NewService(pool),
		Usage:         usage.NewService(pool),
	})

	listener, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return err
	}
	handler, _ := server.Routes()
	return httpapi.Serve(ctx, listener, handler, logger)
}
